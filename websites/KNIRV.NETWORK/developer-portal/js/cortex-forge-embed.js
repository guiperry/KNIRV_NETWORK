/**
 * KNIRV Cortex Forge embed contract (T-228, pivot §4.1 and §13.5/§13.6).
 *
 * The developer portal embeds the Forge (FORGE.KNIRV.COM) in an iframe. The only
 * traffic across that boundary is this postMessage contract:
 *
 *   portal -> Forge  { type: 'knirv.forge.request', version: 1, action, requestId }
 *   Forge  -> portal { type: 'knirv.forge.response', version: 1, requestId, status }
 *
 *   action: 'create-cortex' | 'status'
 *   status: 'created' | 'pending' | 'none' | 'error'   (status only: no Cortex id, no contents)
 *
 * Trust rules:
 *   - Outbound messages are posted ONLY to FORGE_ORIGIN (exact string, never '*').
 *   - Inbound messages are accepted ONLY when event.origin === FORGE_ORIGIN exactly,
 *     event.source is the embedded frame's window, the shape has exactly the keys
 *     above, and requestId matches a pending request. Everything else is ignored.
 *   - The portal never reads the iframe's document or window properties.
 *
 * Browser: exposes window.KNIRVCortexForgeEmbed. Node/jest: module.exports.
 */
(function (root, factory) {
    var api = factory();
    if (typeof module !== 'undefined' && module.exports) {
        module.exports = api;
    } else {
        root.KNIRVCortexForgeEmbed = api;
    }
})(typeof window !== 'undefined' ? window : globalThis, function () {
    'use strict';

    var FORGE_ORIGIN = 'https://forge.knirv.com';
    var REQUEST_TYPE = 'knirv.forge.request';
    var RESPONSE_TYPE = 'knirv.forge.response';
    var VERSION = 1;

    var ACTIONS = Object.freeze({
        CREATE_CORTEX: 'create-cortex',
        STATUS: 'status'
    });
    var STATUSES = Object.freeze(['created', 'pending', 'none', 'error']);
    var REQUEST_ID_RE = /^[A-Za-z0-9-]{8,64}$/;
    var RESPONSE_KEYS = ['requestId', 'status', 'type', 'version'];

    function isKnownAction(action) {
        return Object.keys(ACTIONS).some(function (k) { return ACTIONS[k] === action; });
    }

    function defaultRequestId() {
        if (typeof crypto !== 'undefined' && crypto.randomUUID) {
            return crypto.randomUUID();
        }
        var bytes = [];
        for (var i = 0; i < 16; i++) {
            bytes.push(Math.floor(Math.random() * 256).toString(16).padStart(2, '0'));
        }
        return bytes.join('');
    }

    function buildRequest(action, requestId) {
        if (!isKnownAction(action)) {
            throw new Error('forge embed: unknown action');
        }
        if (typeof requestId !== 'string' || !REQUEST_ID_RE.test(requestId)) {
            throw new Error('forge embed: bad requestId');
        }
        return { type: REQUEST_TYPE, version: VERSION, action: action, requestId: requestId };
    }

    // Strict shape check on an inbound data object. Extra keys are refused.
    function isValidResponseData(data, pending) {
        if (data === null || typeof data !== 'object' || Array.isArray(data)) return false;
        var keys = Object.keys(data).sort();
        if (keys.length !== RESPONSE_KEYS.length) return false;
        for (var i = 0; i < keys.length; i++) {
            if (keys[i] !== RESPONSE_KEYS[i]) return false;
        }
        if (data.type !== RESPONSE_TYPE) return false;
        if (data.version !== VERSION) return false;
        if (STATUSES.indexOf(data.status) === -1) return false;
        if (typeof data.requestId !== 'string' || !Object.prototype.hasOwnProperty.call(pending, data.requestId)) {
            return false;
        }
        return true;
    }

    /**
     * createEmbedClient
     *   getFrameWindow: () => the iframe's contentWindow (or null). Used for the source check and
     *                   for postMessage. It is the only thing the client touches on the frame.
     *   onReply:        ({ requestId, action, status }) => void
     *   makeRequestId:  optional () => string
     */
    function createEmbedClient(options) {
        var getFrameWindow = options && options.getFrameWindow;
        var onReply = options && options.onReply;
        var makeRequestId = (options && options.makeRequestId) || defaultRequestId;
        if (typeof getFrameWindow !== 'function' || typeof onReply !== 'function') {
            throw new Error('forge embed: getFrameWindow and onReply are required');
        }

        var pending = Object.create(null);

        function request(action) {
            var frameWindow = getFrameWindow();
            if (!frameWindow) {
                throw new Error('forge embed: frame is not loaded');
            }
            var requestId = makeRequestId();
            var message = buildRequest(action, requestId);
            frameWindow.postMessage(message, FORGE_ORIGIN);
            pending[requestId] = action;
            return requestId;
        }

        function receive(event) {
            if (!event || event.origin !== FORGE_ORIGIN) return false;
            var frameWindow = getFrameWindow();
            if (!frameWindow || event.source !== frameWindow) return false;
            if (!isValidResponseData(event.data, pending)) return false;
            var requestId = event.data.requestId;
            var action = pending[requestId];
            delete pending[requestId]; // one reply per request; replays are ignored
            onReply({ requestId: requestId, action: action, status: event.data.status });
            return true;
        }

        function pendingCount() {
            return Object.keys(pending).length;
        }

        return { request: request, receive: receive, pendingCount: pendingCount };
    }

    return Object.freeze({
        FORGE_ORIGIN: FORGE_ORIGIN,
        REQUEST_TYPE: REQUEST_TYPE,
        RESPONSE_TYPE: RESPONSE_TYPE,
        VERSION: VERSION,
        ACTIONS: ACTIONS,
        STATUSES: STATUSES,
        buildRequest: buildRequest,
        isValidResponseData: isValidResponseData,
        createEmbedClient: createEmbedClient
    });
});
