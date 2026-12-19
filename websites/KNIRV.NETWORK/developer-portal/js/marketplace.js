/**
 * KNIRV Marketplace shared JS (T-242 unit MP6).
 *
 * One module for the four marketplace pages (browse, skill detail, earnings,
 * admin review). It talks to the API shape of DESIGN_T242_MARKETPLACE v4
 * (§2.2 routes, §3.1 listing, §3.2 install):
 *
 *   GET  /api/marketplace/listings                       public browse
 *   GET  /api/marketplace/listings/{id}                  public detail
 *   POST /api/marketplace/listings                       Cortex-signed publish
 *   POST /api/marketplace/listings/{id}/revoke           Cortex-signed
 *   POST /api/marketplace/listings/{id}/install          Cortex-signed grant
 *   GET  /api/marketplace/installs                       session
 *   GET  /api/marketplace/earnings                       session
 *   POST /api/marketplace/admin/listings/{id}/review     session + admin
 *
 * Holds, named (the design does not pin them; MP1-MP3 own the final shape):
 * - the list/installs/earnings envelopes: the client accepts a bare array or
 *   {listings}, {installs}, {lines|feed_lines|entries} and {balance_nrn};
 * - the Forge message shape: only the intent name `sign-marketplace` is fixed
 *   (design §8, SPEC:100); the request/reply fields below are a proposal and
 *   the Forge side (T-227/T-228) is the owner.
 *
 * Hard rules:
 * - The portal NEVER holds a Cortex key. Signing goes through the Forge iframe
 *   (postMessage) and returns only a signature; with no Forge the action is
 *   unavailable and the page says so.
 * - Every page fails closed: a listing is installable only when the API says
 *   `active`; USD and NRN are shown together, and with no exact rate the page
 *   shows the USD price and "NRN unavailable", never a guessed number.
 * - API data is rendered with textContent (never innerHTML), so a hostile
 *   manifest cannot inject markup.
 */
(function (global) {
    'use strict';

    const API = {
        listings: '/api/marketplace/listings',
        listing: (id) => '/api/marketplace/listings/' + encodeURIComponent(id),
        revoke: (id) => '/api/marketplace/listings/' + encodeURIComponent(id) + '/revoke',
        install: (id) => '/api/marketplace/listings/' + encodeURIComponent(id) + '/install',
        installs: '/api/marketplace/installs',
        earnings: '/api/marketplace/earnings',
        review: (id) => '/api/marketplace/admin/listings/' + encodeURIComponent(id) + '/review',
        tokenPrice: '/oracle/v3/token/price',
    };

    const STATUS = {
        PENDING: 'pending',
        ACTIVE: 'active',
        REJECTED: 'rejected',
        REVOKED: 'revoked',
    };

    // The one fixed Forge intent (design §8). The message fields are a
    // proposal until T-227/T-228 fix the contract.
    const FORGE_INTENT = 'sign-marketplace';
    const FORGE_REQUEST = 'knirv-forge-request';
    const FORGE_RESPONSE = 'knirv-forge-response';

    class MarketplaceError extends Error {
        constructor(code, message) {
            super(message);
            this.name = 'MarketplaceError';
            this.code = code;
        }
    }

    // ---- exact decimal math (no float64 on money) -------------------------

    // parseDecimal returns {units: BigInt, scale: int} for a non-negative
    // decimal string, or null.
    function parseDecimal(value) {
        if (typeof value !== 'string') return null;
        const text = value.trim();
        if (!/^\d+(\.\d+)?$/.test(text)) return null;
        const [whole, fraction = ''] = text.split('.');
        return { units: BigInt(whole + fraction), scale: fraction.length };
    }

    // divCeil rounds a non-negative rational up: ceil(a / b).
    function divCeil(a, b) {
        if (b <= 0n) return null;
        return (a + b - 1n) / b;
    }

    function pow10(n) {
        return 10n ** BigInt(n);
    }

    // nrnForUsd converts a USD price to NRN at usdPerNrn, rounded UP so a
    // display never undercharges. It returns a decimal string with at most 18
    // fraction digits, or null when either input is not exact.
    function nrnForUsd(priceUsd, usdPerNrn) {
        const price = parseDecimal(priceUsd);
        const rate = parseDecimal(usdPerNrn);
        if (!price || !rate || rate.units === 0n) return null;
        const precision = 18;
        const numerator = price.units * pow10(rate.scale + precision);
        const denominator = rate.units * pow10(price.scale);
        const scaled = divCeil(numerator, denominator);
        if (scaled === null) return null;
        const digits = scaled.toString().padStart(precision + 1, '0');
        const whole = digits.slice(0, digits.length - precision);
        const fraction = digits.slice(digits.length - precision).replace(/0+$/, '');
        return fraction ? whole + '.' + fraction : whole;
    }

    // priceView is what every page shows: the USD price always, the NRN only
    // from an exact rate. rate is the ORA-1 string or null/undefined.
    function priceView(listing, rate) {
        const manifest = (listing && listing.manifest) || {};
        const usd = typeof manifest.price_usd === 'string' ? manifest.price_usd : '';
        const nrn = rate ? nrnForUsd(usd, rate) : null;
        return {
            usd: usd || null,
            nrn: nrn,
            nrnLabel: nrn === null ? 'NRN unavailable' : 'NRN at today\'s rate (the ticket\'s signed amount is final)',
        };
    }

    // isInstallable is the fail-closed rule: only an API `active` listing.
    function isInstallable(listing) {
        return !!listing && listing.status === STATUS.ACTIVE;
    }

    function statusClass(status) {
        switch (status) {
            case STATUS.ACTIVE: return 'status-active';
            case STATUS.PENDING: return 'status-pending';
            case STATUS.REJECTED:
            case STATUS.REVOKED: return 'status-error';
            default: return '';
        }
    }

    // asList accepts the bare array or the named envelope field.
    function asList(data, field) {
        if (Array.isArray(data)) return data;
        if (data && Array.isArray(data[field])) return data[field];
        return [];
    }

    function errorText(status, data) {
        if (data && typeof data.error === 'string') return data.error;
        if (status === 401) return 'Sign in first (this page needs a session).';
        if (status === 403) return 'This account is not allowed to do that.';
        if (status === 404) return 'Not found.';
        if (status === 409) return 'The marketplace refused: the listing or install state changed.';
        if (status === 503) return 'The marketplace is unavailable right now.';
        return 'The marketplace answered ' + status + '.';
    }

    // ---- the API client ---------------------------------------------------

    class MarketplaceClient {
        constructor(options) {
            const opts = options || {};
            this.apiBase = String(opts.apiBase || '').replace(/\/+$/, '');
            this.fetchImpl = opts.fetchImpl || (typeof global.fetch === 'function' ? global.fetch.bind(global) : null);
            this.token = opts.token || null; // a session bearer, never a Cortex key
            this.now = opts.now || (() => Date.now());
        }

        setToken(token) {
            this.token = token || null;
        }

        async request(path, options) {
            const opts = options || {};
            if (!this.fetchImpl) throw new MarketplaceError('no_fetch', 'This browser has no fetch.');
            const headers = { Accept: 'application/json' };
            if (opts.body !== undefined) headers['Content-Type'] = 'application/json';
            if (opts.auth) {
                if (!this.token) throw new MarketplaceError('no_session', 'Sign in to use this page.');
                headers.Authorization = 'Bearer ' + this.token;
            }
            let response;
            try {
                response = await this.fetchImpl(this.apiBase + path, {
                    method: opts.method || 'GET',
                    headers,
                    body: opts.body === undefined ? undefined : JSON.stringify(opts.body),
                });
            } catch (err) {
                throw new MarketplaceError('network', 'The marketplace API could not be reached.');
            }
            let data = null;
            try {
                data = await response.json();
            } catch (err) {
                data = null;
            }
            if (!response.ok) {
                throw new MarketplaceError('http_' + response.status, errorText(response.status, data));
            }
            return data;
        }

        listListings() {
            return this.request(API.listings);
        }

        getListing(id) {
            if (!id) return Promise.reject(new MarketplaceError('bad_id', 'A listing id is required.'));
            return this.request(API.listing(id));
        }

        listInstalls() {
            return this.request(API.installs, { auth: true });
        }

        earnings() {
            return this.request(API.earnings, { auth: true });
        }

        review(id, decision, reason) {
            if (decision !== 'approve' && decision !== 'reject') {
                return Promise.reject(new MarketplaceError('bad_decision', 'The decision must be approve or reject.'));
            }
            return this.request(API.review(id), { method: 'POST', auth: true, body: { decision, reason: reason || '' } });
        }

        tokenPrice() {
            return this.request(API.tokenPrice);
        }
    }

    // ---- signing: the Forge iframe, never a key ---------------------------

    // ForgeSigner asks the embedded Forge for a signature over one canonical
    // payload. It resolves {envelope, signature, public_key, address} and
    // nothing else; it never sees or returns a private key.
    class ForgeSigner {
        constructor(forgeWindow, origin, options) {
            this.forgeWindow = forgeWindow || null;
            this.origin = origin || null;
            this.intent = (options && options.intent) || FORGE_INTENT;
            this.timeoutMs = (options && options.timeoutMs) || 30000;
            this.nextID = 0;
        }

        available() {
            return !!(this.forgeWindow && this.origin && typeof this.forgeWindow.postMessage === 'function');
        }

        sign(payload) {
            if (!this.available()) {
                return Promise.reject(new MarketplaceError('no_signer', 'No Forge signer is embedded; use the CLI to sign.'));
            }
            if (typeof payload !== 'string' || payload === '') {
                return Promise.reject(new MarketplaceError('bad_payload', 'The signed payload must be a non-empty string.'));
            }
            return new Promise((resolve, reject) => {
                const id = String(++this.nextID);
                const timer = setTimeout(() => {
                    global.removeEventListener('message', onMessage);
                    reject(new MarketplaceError('signer_timeout', 'The Forge did not answer.'));
                }, this.timeoutMs);
                const onMessage = (event) => {
                    if (event.origin !== this.origin) return;
                    // Only the embedded Forge answers this request.
                    if (event.source !== this.forgeWindow) return;
                    const data = event.data;
                    if (!data || data.type !== FORGE_RESPONSE || data.intent !== this.intent || data.id !== id) return;
                    clearTimeout(timer);
                    global.removeEventListener('message', onMessage);
                    if (!data.ok || !data.signature || !data.signature.signature) {
                        reject(new MarketplaceError('signer_refused', 'The Forge refused to sign.'));
                        return;
                    }
                    const sig = data.signature;
                    resolve({ envelope: sig.envelope, signature: sig.signature, public_key: sig.public_key, address: sig.address });
                };
                global.addEventListener('message', onMessage);
                this.forgeWindow.postMessage({ type: FORGE_REQUEST, intent: this.intent, id, payload }, this.origin);
            });
        }
    }

    // ---- DOM helpers ------------------------------------------------------

    function element(tag, className, text) {
        const node = document.createElement(tag);
        if (className) node.className = className;
        if (text !== undefined) node.textContent = String(text);
        return node;
    }

    function clear(node) {
        while (node.firstChild) node.removeChild(node.firstChild);
    }

    function notice(container, kind, text) {
        const box = element('div', 'notification notification-' + kind, text);
        container.appendChild(box);
        return box;
    }

    function badge(status) {
        return element('span', 'status-badge ' + statusClass(status), status || 'unknown');
    }

    function priceLine(listing, rate) {
        const view = priceView(listing, rate);
        const row = element('div', 'marketplace-price');
        row.appendChild(element('strong', '', view.usd === null ? 'USD price unavailable' : 'USD ' + view.usd));
        row.appendChild(element('span', '', ' · ' + (view.nrn === null ? view.nrnLabel : 'NRN ' + view.nrn)));
        if (view.nrn !== null) row.appendChild(element('span', 'marketplace-note', ' (' + view.nrnLabel + ')'));
        return row;
    }

    // ---- page: browse -----------------------------------------------------

    function filterListings(listings, filters) {
        const f = filters || {};
        const publisher = (f.publisher || '').trim().toLowerCase();
        const capability = (f.capability || '').trim().toLowerCase();
        return (listings || []).filter((listing) => {
            const manifest = (listing && listing.manifest) || {};
            if (publisher && !String(listing.publisher_cortex_id || manifest.publisher_cortex_id || '').toLowerCase().includes(publisher)) return false;
            if (capability) {
                const caps = Array.isArray(manifest.required_capabilities) ? manifest.required_capabilities : [];
                if (!caps.some((cap) => String(cap).toLowerCase().includes(capability))) return false;
            }
            return true;
        });
    }

    function renderListingCard(listing, rate) {
        const card = element('div', 'glass-card marketplace-card');
        const head = element('div', 'marketplace-card-head');
        const link = element('a', 'marketplace-title', (listing.manifest && listing.manifest.skill_id) || listing.listing_id || 'listing');
        link.href = 'marketplace-skill.html?id=' + encodeURIComponent(listing.listing_id || '');
        head.appendChild(link);
        head.appendChild(badge(listing.status));
        card.appendChild(head);
        card.appendChild(element('div', 'marketplace-meta',
            'Publisher: ' + ((listing.manifest && listing.manifest.publisher_cortex_id) || listing.publisher_cortex_id || 'unknown')));
        card.appendChild(element('div', 'marketplace-meta',
            'Version: ' + String((listing.manifest && listing.manifest.version) || '?')));
        card.appendChild(priceLine(listing, rate));
        if (!isInstallable(listing)) {
            card.appendChild(element('div', 'marketplace-note', 'Not installable while its status is ' + (listing.status || 'unknown') + '.'));
        }
        return card;
    }

    function renderBrowse(container, listings, filters, rate) {
        clear(container);
        const shown = filterListings(listings, filters);
        if (shown.length === 0) {
            notice(container, 'info', 'No listings match.');
            return;
        }
        shown.forEach((listing) => container.appendChild(renderListingCard(listing, rate)));
    }

    // ---- page: skill detail ----------------------------------------------

    function renderSkill(container, listing, rate) {
        clear(container);
        if (!listing) {
            notice(container, 'error', 'The listing was not found.');
            return;
        }
        const manifest = listing.manifest || {};
        const card = element('div', 'glass-card marketplace-card');
        const head = element('div', 'marketplace-card-head');
        head.appendChild(element('h2', 'marketplace-title', manifest.skill_id || listing.listing_id || 'listing'));
        head.appendChild(badge(listing.status));
        card.appendChild(head);
        card.appendChild(element('div', 'marketplace-meta', 'Version: ' + String(manifest.version || '?')));
        card.appendChild(element('div', 'marketplace-meta', 'Publisher: ' + String(manifest.publisher_cortex_id || listing.publisher_cortex_id || 'unknown')));
        card.appendChild(element('div', 'marketplace-meta', 'Artifact: ' + String(listing.artifact_uri || 'not stated')));
        card.appendChild(element('div', 'marketplace-meta', 'Resource: ' + String(listing.resource || 'not stated')));
        card.appendChild(priceLine(listing, rate));

        const caps = Array.isArray(manifest.required_capabilities) ? manifest.required_capabilities : [];
        card.appendChild(element('h3', '', 'A grant must include these capabilities'));
        const list = element('ul', 'marketplace-caps');
        if (caps.length === 0) {
            list.appendChild(element('li', '', 'none stated'));
        } else {
            caps.forEach((cap) => list.appendChild(element('li', 'code-block', cap)));
        }
        card.appendChild(list);

        const button = element('button', 'btn-primary', 'Install');
        button.disabled = !isInstallable(listing);
        button.title = isInstallable(listing)
            ? 'Signing is not available in the portal yet; use the CLI.'
            : 'This listing is ' + (listing.status || 'unknown') + ' and cannot be installed.';
        card.appendChild(button);
        card.appendChild(element('p', 'marketplace-note',
            'The portal never holds your Cortex key. Install and publish are signed by the Forge iframe (not embedded yet, T-227/T-228) or by the CLI.'));
        container.appendChild(card);
    }

    // ---- page: earnings ---------------------------------------------------

    function renderEarnings(container, earnings) {
        clear(container);
        const data = earnings || {};
        const card = element('div', 'glass-card marketplace-card');
        card.appendChild(element('h2', 'marketplace-title', 'Publisher earnings'));
        const balance = data.balance_nrn !== undefined ? data.balance_nrn : data.balance;
        card.appendChild(element('div', 'marketplace-balance', 'Balance: ' + (balance === undefined ? 'unavailable' : String(balance) + ' NRN')));
        if (data.balance_usd !== undefined) {
            card.appendChild(element('div', 'marketplace-meta', 'USD value: ' + String(data.balance_usd)));
        }
        container.appendChild(card);

        const lines = asList(data.lines || data.feed_lines || data.entries || [], 'lines');
        const table = element('table', 'data-table');
        const thead = element('thead');
        const hr = element('tr');
        ['Kind', 'Amount NRN', 'Ref', 'When'].forEach((h) => hr.appendChild(element('th', '', h)));
        thead.appendChild(hr);
        table.appendChild(thead);
        const tbody = element('tbody');
        if (lines.length === 0) {
            const tr = element('tr');
            const td = element('td', '', 'No feed lines.');
            td.colSpan = 4;
            tr.appendChild(td);
            tbody.appendChild(tr);
        }
        lines.forEach((line) => {
            const tr = element('tr');
            tr.appendChild(element('td', '', line.kind || '?'));
            tr.appendChild(element('td', '', line.amount_nrn === undefined ? '?' : String(line.amount_nrn)));
            tr.appendChild(element('td', 'code-block', line.ref || ''));
            tr.appendChild(element('td', '', line.at_unix ? new Date(line.at_unix * 1000).toISOString() : ''));
            tbody.appendChild(tr);
        });
        table.appendChild(tbody);
        container.appendChild(table);
    }

    // ---- page: admin review ----------------------------------------------

    function pendingListings(listings) {
        return (listings || []).filter((listing) => listing && listing.status === STATUS.PENDING);
    }

    function renderAdmin(container, listings, handlers) {
        clear(container);
        const pending = pendingListings(listings);
        if (pending.length === 0) {
            notice(container, 'info', 'The review queue is empty.');
            return;
        }
        pending.forEach((listing) => {
            const manifest = listing.manifest || {};
            const card = element('div', 'glass-card marketplace-card');
            const head = element('div', 'marketplace-card-head');
            head.appendChild(element('h2', 'marketplace-title', listing.listing_id || manifest.skill_id || 'listing'));
            head.appendChild(badge(listing.status));
            card.appendChild(head);
            card.appendChild(element('div', 'marketplace-meta', 'Publisher: ' + String(manifest.publisher_cortex_id || listing.publisher_cortex_id || 'unknown')));
            card.appendChild(element('div', 'marketplace-meta', 'Artifact: ' + String(listing.artifact_uri || 'not stated')));
            card.appendChild(priceLine(listing, null));

            const reason = element('input', 'form-input');
            reason.placeholder = 'Reason (kept on a rejection)';
            card.appendChild(reason);
            const row = element('div', 'marketplace-actions');
            const approve = element('button', 'btn-primary', 'Approve');
            const reject = element('button', 'btn-outline', 'Reject');
            const act = (decision) => () => {
                if (handlers && typeof handlers.review === 'function') {
                    handlers.review(listing.listing_id, decision, reason.value);
                }
            };
            approve.addEventListener('click', act('approve'));
            reject.addEventListener('click', act('reject'));
            row.appendChild(approve);
            row.appendChild(reject);
            card.appendChild(row);
            container.appendChild(card);
        });
    }

    // ---- wiring -----------------------------------------------------------

    function sessionToken() {
        try {
            return global.localStorage ? global.localStorage.getItem('knirv_dev_token') : null;
        } catch (err) {
            return null;
        }
    }

    function apiBase() {
        return global.KNIRV_MARKETPLACE_API || '';
    }

    // initPage renders the page named by body[data-marketplace-page]. Every
    // failure is shown and leaves the page in its empty, closed state.
    async function initPage(doc, client) {
        const d = doc || document;
        const body = d.body;
        const page = body && body.dataset ? body.dataset.marketplacePage : '';
        const mount = d.getElementById('marketplace-content');
        if (!page || !mount) return;
        const c = client || new MarketplaceClient({ apiBase: apiBase(), token: sessionToken() });
        try {
            if (page === 'browse') {
                const filters = { publisher: '', capability: '' };
                const listings = asList(await c.listListings(), 'listings');
                renderBrowse(mount, listings, filters);
                const apply = () => {
                    filters.publisher = (d.getElementById('filter-publisher') || {}).value || '';
                    filters.capability = (d.getElementById('filter-capability') || {}).value || '';
                    renderBrowse(mount, listings, filters);
                };
                ['filter-publisher', 'filter-capability'].forEach((id) => {
                    const input = d.getElementById(id);
                    if (input) input.addEventListener('input', apply);
                });
            } else if (page === 'skill') {
                const id = new URLSearchParams(global.location ? global.location.search : '').get('id');
                const listing = await c.getListing(id);
                renderSkill(mount, listing && listing.listing ? listing.listing : listing);
            } else if (page === 'earnings') {
                renderEarnings(mount, await c.earnings());
            } else if (page === 'admin') {
                // One handler object, reused after every re-render: a fresh empty
                // one would leave the re-rendered buttons dead.
                const handlers = {
                    review: async (id, decision, reason) => {
                        try {
                            await c.review(id, decision, reason);
                            renderAdmin(mount, asList(await c.listListings(), 'listings'), handlers);
                        } catch (err) {
                            notice(mount, 'error', err.message);
                        }
                    },
                };
                renderAdmin(mount, asList(await c.listListings(), 'listings'), handlers);
            }
        } catch (err) {
            clear(mount);
            notice(mount, 'error', err && err.message ? err.message : 'The marketplace page could not load.');
        }
    }

    const exported = {
        API,
        STATUS,
        FORGE_INTENT,
        MarketplaceError,
        MarketplaceClient,
        ForgeSigner,
        parseDecimal,
        nrnForUsd,
        priceView,
        isInstallable,
        statusClass,
        asList,
        filterListings,
        pendingListings,
        renderBrowse,
        renderSkill,
        renderEarnings,
        renderAdmin,
        initPage,
        sessionToken,
    };

    if (typeof module !== 'undefined' && module.exports) {
        module.exports = exported;
    }
    global.knirvMarketplace = exported;
    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', () => {
            initPage(document).catch((err) => {
                if (typeof console !== 'undefined') console.error('marketplace page:', err);
            });
        });
    }
})(typeof window !== 'undefined' ? window : globalThis);
