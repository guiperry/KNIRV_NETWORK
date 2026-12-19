/**
 * Tests for the KNIRV Marketplace shared JS (T-242 MP6).
 *
 * The API shape is DESIGN_T242_MARKETPLACE v4 §2.2/§3.1; the list/earnings
 * envelopes are holds, so the client must tolerate the named variants.
 */

const fs = require('fs');
const path = require('path');
const { JSDOM } = require('jsdom');

const mp = require('../js/marketplace.js');

const portalRoot = path.join(__dirname, '..');

function listing(overrides = {}) {
  const base = {
    listing_id: 'skill-a@1',
    status: 'active',
    manifest: {
      skill_id: 'skill-a',
      version: 1,
      publisher_cortex_id: 'cortex-00000000000000000000000000000001',
      price_usd: '12.50',
      content_digest: 'ab'.repeat(32),
      artifact_digest: 'cd'.repeat(32),
      required_capabilities: ['record:write', 'record:read'],
    },
    resource: 'knirv://cortex/cortex-00000000000000000000000000000001/skill/a',
    artifact_uri: 'ipfs://bafy',
  };
  return Object.assign(base, overrides);
}

describe('marketplace money display', () => {
  it('converts USD to NRN exactly at the rate', () => {
    expect(mp.nrnForUsd('10.00', '0.25')).toBe('40');
    expect(mp.nrnForUsd('12.50', '0.5')).toBe('25');
  });

  it('rounds the NRN up, never down', () => {
    expect(mp.nrnForUsd('1', '3')).toBe('0.333333333333333334');
    expect(mp.nrnForUsd('0.01', '3')).toBe('0.003333333333333334');
  });

  it('refuses non-exact inputs instead of guessing', () => {
    expect(mp.nrnForUsd('1e-3', '1')).toBeNull();
    expect(mp.nrnForUsd('abc', '1')).toBeNull();
    expect(mp.nrnForUsd('-1', '1')).toBeNull();
    expect(mp.nrnForUsd('1', '0')).toBeNull();
    expect(mp.nrnForUsd('1', '')).toBeNull();
  });

  it('shows the USD price and the NRN estimate together', () => {
    const view = mp.priceView(listing(), '0.5');
    expect(view.usd).toBe('12.50');
    expect(view.nrn).toBe('25');
  });

  it('shows the USD price and NRN unavailable when the rate is missing', () => {
    const view = mp.priceView(listing(), null);
    expect(view.usd).toBe('12.50');
    expect(view.nrn).toBeNull();
    expect(view.nrnLabel).toBe('NRN unavailable');
  });
});

describe('marketplace installability', () => {
  it('is installable only when the API says active', () => {
    expect(mp.isInstallable(listing({ status: 'active' }))).toBe(true);
    for (const status of ['pending', 'rejected', 'revoked', '']) {
      expect(mp.isInstallable(listing({ status }))).toBe(false);
    }
    expect(mp.isInstallable(null)).toBe(false);
    expect(mp.isInstallable({})).toBe(false);
  });

  it('lists only pending listings for review', () => {
    const all = [listing({ listing_id: 'a', status: 'pending' }), listing({ listing_id: 'b', status: 'active' }), listing({ listing_id: 'c', status: 'pending' })];
    expect(mp.pendingListings(all).map((l) => l.listing_id)).toEqual(['a', 'c']);
  });
});

describe('marketplace browse', () => {
  it('filters by publisher', () => {
    const all = [listing({ listing_id: 'a' }), listing({ listing_id: 'b', manifest: Object.assign({}, listing().manifest, { publisher_cortex_id: 'cortex-ffffffffffffffffffffffffffffffff' }) })];
    const shown = mp.filterListings(all, { publisher: 'cortex-ffff' });
    expect(shown.map((l) => l.listing_id)).toEqual(['b']);
  });

  it('filters by capability substring', () => {
    const all = [listing({ listing_id: 'a' }), listing({ listing_id: 'b', manifest: Object.assign({}, listing().manifest, { required_capabilities: ['billing:read'] }) })];
    expect(mp.filterListings(all, { capability: 'record:' }).map((l) => l.listing_id)).toEqual(['a']);
  });

  it('takes the bare array or a named envelope, and nothing else', () => {
    expect(mp.asList([1, 2], 'listings')).toEqual([1, 2]);
    expect(mp.asList({ listings: [3] }, 'listings')).toEqual([3]);
    expect(mp.asList({ installs: [4] }, 'installs')).toEqual([4]);
    expect(mp.asList({ nope: true }, 'listings')).toEqual([]);
    expect(mp.asList(null, 'listings')).toEqual([]);
  });
});

describe('marketplace rendering', () => {
  let dom;
  let doc;
  beforeEach(() => {
    dom = new JSDOM('<!doctype html><html><body><div id="mount"></div></body></html>');
    doc = dom.window.document;
    global.document = doc;
  });
  afterEach(() => {
    delete global.document;
  });

  it('marks a pending listing not installable and an active one installable', () => {
    const mount = doc.getElementById('mount');
    mp.renderSkill(mount, listing({ status: 'pending' }), null);
    expect(mount.querySelector('button').disabled).toBe(true);
    mp.renderSkill(mount, listing({ status: 'active' }), null);
    expect(mount.querySelector('button').disabled).toBe(false);
  });

  it('shows USD and NRN unavailable without a rate on the detail page', () => {
    const mount = doc.getElementById('mount');
    mp.renderSkill(mount, listing(), null);
    const text = mount.textContent;
    expect(text).toContain('USD 12.50');
    expect(text).toContain('NRN unavailable');
  });

  it('renders manifest fields as text, never as markup', () => {
    const mount = doc.getElementById('mount');
    const hostile = listing();
    hostile.manifest = Object.assign({}, hostile.manifest, { skill_id: '<img src=x onerror=alert(1)>' });
    mp.renderSkill(mount, hostile, '1');
    expect(mount.querySelector('img')).toBeNull();
    expect(mount.textContent).toContain('<img src=x onerror=alert(1)>');
  });

  it('shows an empty review queue as a notice, not a listing', () => {
    const mount = doc.getElementById('mount');
    mp.renderAdmin(mount, [listing({ status: 'active' })], {});
    expect(mount.textContent).toContain('review queue is empty');
    expect(mount.querySelector('.marketplace-card')).toBeNull();
  });
});

describe('marketplace client', () => {
  function response(status, body) {
    return { ok: status >= 200 && status < 300, status, json: async () => body };
  }

  it('fails closed on an HTTP error', async () => {
    const client = new mp.MarketplaceClient({ fetchImpl: async () => response(503, { error: 'unavailable' }) });
    await expect(client.listListings()).rejects.toMatchObject({ code: 'http_503' });
  });

  it('refuses a session route without a token', async () => {
    const fetchImpl = jest.fn();
    const client = new mp.MarketplaceClient({ fetchImpl });
    await expect(client.earnings()).rejects.toMatchObject({ code: 'no_session' });
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('sends the session bearer on session routes, never a Cortex key', async () => {
    const fetchImpl = jest.fn(async () => response(200, { balance_nrn: '0' }));
    const client = new mp.MarketplaceClient({ fetchImpl, token: 'session-jwt' });
    await client.earnings();
    const [, init] = fetchImpl.mock.calls[0];
    expect(init.headers.Authorization).toBe('Bearer session-jwt');
    expect(JSON.stringify(init)).not.toMatch(/private|secret|seed/i);
  });

  it('reaches the design routes', async () => {
    const fetchImpl = jest.fn(async () => response(200, {}));
    const client = new mp.MarketplaceClient({ fetchImpl, token: 't' });
    await client.getListing('skill-a@1');
    await client.review('skill-a@1', 'approve', 'looks fine');
    expect(fetchImpl.mock.calls[0][0]).toBe('/api/marketplace/listings/skill-a%401');
    expect(fetchImpl.mock.calls[1][0]).toBe('/api/marketplace/admin/listings/skill-a%401/review');
    expect(JSON.parse(fetchImpl.mock.calls[1][1].body)).toEqual({ decision: 'approve', reason: 'looks fine' });
  });

  it('refuses a review decision it does not understand', async () => {
    const fetchImpl = jest.fn();
    const client = new mp.MarketplaceClient({ fetchImpl, token: 't' });
    await expect(client.review('x', 'maybe')).rejects.toMatchObject({ code: 'bad_decision' });
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('turns a transport failure into one fixed error', async () => {
    const client = new mp.MarketplaceClient({ fetchImpl: async () => { throw new Error('down'); } });
    await expect(client.listListings()).rejects.toMatchObject({ code: 'network' });
  });
});

describe('marketplace forge signer', () => {
  it('is unavailable without a Forge and says so', async () => {
    const signer = new mp.ForgeSigner(null, null);
    expect(signer.available()).toBe(false);
    await expect(signer.sign('payload')).rejects.toMatchObject({ code: 'no_signer' });
  });

  it('returns only the signature fields, never a key', async () => {
    const listeners = {};
    const oldAdd = global.addEventListener;
    const oldRemove = global.removeEventListener;
    global.addEventListener = (type, fn) => { listeners[type] = fn; };
    global.removeEventListener = (type, fn) => { if (listeners[type] === fn) delete listeners[type]; };
    try {
      const forgeWindow = { postMessage: jest.fn() };
      const signer = new mp.ForgeSigner(forgeWindow, 'https://forge.example');
      const pending = signer.sign('the-payload');
      const posted = forgeWindow.postMessage.mock.calls[0][0];
      expect(posted).toMatchObject({ type: 'knirv-forge-request', intent: 'sign-marketplace', payload: 'the-payload' });
      expect(forgeWindow.postMessage.mock.calls[0][1]).toBe('https://forge.example');
      const reply = (overrides) => Object.assign({
        origin: 'https://forge.example',
        source: forgeWindow,
        data: { type: 'knirv-forge-response', intent: 'sign-marketplace', id: posted.id, ok: true, signature: { envelope: 'e', signature: 's', public_key: 'p', address: 'a', private_key: 'never' } },
      }, overrides);
      // Another origin, another window and another request id are ignored.
      listeners.message(reply({ origin: 'https://evil.example' }));
      listeners.message(reply({ source: {} }));
      listeners.message(reply({ data: Object.assign({}, reply().data, { id: 'other' }) }));
      listeners.message(reply({}));
      const sig = await pending;
      expect(sig).toEqual({ envelope: 'e', signature: 's', public_key: 'p', address: 'a' });
      expect(Object.keys(sig).sort()).toEqual(['address', 'envelope', 'public_key', 'signature']);
    } finally {
      global.addEventListener = oldAdd;
      global.removeEventListener = oldRemove;
    }
  });
});

describe('marketplace portal pages', () => {
  const pages = ['marketplace.html', 'marketplace-skill.html', 'marketplace-earnings.html', 'marketplace-admin.html'];

  it.each(pages)('%s exists, loads the shared JS and has its mount', (page) => {
    const file = path.join(portalRoot, page);
    expect(fs.existsSync(file)).toBe(true);
    const html = fs.readFileSync(file, 'utf8');
    expect(html).toContain('js/marketplace.js');
    expect(html).toContain('id="marketplace-content"');
    expect(html).toMatch(/data-marketplace-page="(browse|skill|earnings|admin)"/);
  });

  it('the README no longer promises a missing skill-registry page', () => {
    const readme = fs.readFileSync(path.join(portalRoot, 'README.md'), 'utf8');
    expect(readme).not.toContain('skill-registry.html');
    expect(readme).toContain('marketplace.html');
  });
});

describe('marketplace admin page', () => {
  let dom;
  beforeEach(() => {
    dom = new JSDOM('<!doctype html><html><body data-marketplace-page="admin"><div id="marketplace-content"></div></body></html>');
    global.document = dom.window.document;
  });
  afterEach(() => {
    delete global.document;
  });

  it('keeps the review handlers after the first review', async () => {
    const calls = [];
    const client = {
      listListings: async () => ({
        listings: [listing({ listing_id: 'a@1', status: 'pending' }), listing({ listing_id: 'b@1', status: 'pending' })],
      }),
      review: async (id, decision, reason) => {
        calls.push([id, decision, reason]);
        return {};
      },
    };
    await mp.initPage(dom.window.document, client);
    const approve = async (index) => {
      const buttons = dom.window.document.querySelectorAll('.marketplace-actions button');
      buttons[index].click();
      await new Promise((resolve) => setTimeout(resolve, 0));
    };
    await approve(0);
    // The queue re-rendered; its buttons must still work.
    await approve(2);
    expect(calls.map((call) => call[0])).toEqual(['a@1', 'b@1']);
  });
});
