/**
 * Page wiring for cortex-forge.html (T-228). Talks to the Forge only through
 * KNIRVCortexForgeEmbed (postMessage, exact origin). Reads no Forge state.
 */
(function (root) {
    'use strict';

    var embed = root.KNIRVCortexForgeEmbed;
    if (!embed) return;

    var STATUS_TEXT = {
        created: 'Cortex created.',
        pending: 'Cortex request is pending in the Forge.',
        none: 'No Cortex has been created yet.',
        error: 'The Forge reported an error.'
    };

    function init(doc) {
        var frame = doc.getElementById('cf-frame');
        var line = doc.getElementById('cf-status-line');
        var unavailable = doc.getElementById('cf-unavailable');
        var createBtn = doc.getElementById('cf-create');
        var statusBtn = doc.getElementById('cf-status');
        if (!frame || !line || !createBtn || !statusBtn) return;

        var client = embed.createEmbedClient({
            getFrameWindow: function () { return frame.contentWindow; },
            onReply: function (reply) {
                unavailable.hidden = true;
                line.textContent = STATUS_TEXT[reply.status] || 'Unknown status.';
            }
        });

        function ask(action) {
            try {
                client.request(action);
                line.textContent = 'Sent to the Forge...';
                unavailable.hidden = true;
            } catch (err) {
                line.textContent = 'The Forge is not loaded yet.';
                unavailable.hidden = false;
            }
        }

        createBtn.addEventListener('click', function () { ask(embed.ACTIONS.CREATE_CORTEX); });
        statusBtn.addEventListener('click', function () { ask(embed.ACTIONS.STATUS); });
        root.addEventListener('message', function (event) { client.receive(event); });
    }

    if (typeof document !== 'undefined') {
        if (document.readyState === 'loading') {
            document.addEventListener('DOMContentLoaded', function () { init(document); });
        } else {
            init(document);
        }
    }
})(typeof window !== 'undefined' ? window : globalThis);
