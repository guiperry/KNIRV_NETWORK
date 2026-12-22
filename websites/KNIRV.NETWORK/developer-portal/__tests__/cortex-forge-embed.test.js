/**
 * Tests for the Cortex Forge embed contract and page (T-228, owner OQ-480 = A).
 *
 * FORGE.KNIRV.COM is the approved origin. The Forge itself is NOT built here (T-227 has
 * no card yet): it is a stub, a fake window that answers over postMessage.
 */

const fs = require('fs');
const path = require('path');
const { JSDOM } = require('jsdom');

const embed = require('../js/cortex-forge-embed.js');

const portalRoot = path.join(__dirname, '..');
const FORGE = 'https://forge.knirv.com';
const REQ_ID = 'req-000001';

// A fake frame window. Records postMessage calls. Any other property access throws, so a test
// fails if the portal ever reads the frame's contents.
function makeFrameStub() {
  const calls = [];
  const target = {
    postMessage: (msg, origin) => { calls.push({ msg, origin }); },
  };
  const proxy = new Proxy(target, {
    get(t, prop) {
      if (prop === 'postMessage') return t.postMessage;
      throw new Error(`portal read frame property: ${String(prop)}`);
    },
    set() { throw new Error('portal wrote to the frame'); },
  });
  return { proxy, calls };
}

function reply(overrides = {}) {
  return Object.assign({ type: 'knirv.forge.response', version: 1, requestId: REQ_ID, status: 'pending' }, overrides);
}

function makeClient(frame, onReply = jest.fn(), makeRequestId = () => REQ_ID) {
  return embed.createEmbedClient({
    getFrameWindow: () => frame.proxy,
    onReply,
    makeRequestId,
  });
}

describe('contract constants', () => {
  test('forge origin is the exact approved string', () => {
    expect(embed.FORGE_ORIGIN).toBe('https://forge.knirv.com');
  });

  test('actions and statuses are frozen and closed', () => {
    expect(Object.isFrozen(embed.ACTIONS)).toBe(true);
    expect(Object.isFrozen(embed.STATUSES)).toBe(true);
    expect(Object.values(embed.ACTIONS).sort()).toEqual(['create-cortex', 'status']);
    expect(embed.STATUSES.slice().sort()).toEqual(['created', 'error', 'none', 'pending']);
  });
});

describe('outbound requests', () => {
  test('request has the exact shape and is posted only to the exact Forge origin', () => {
    const frame = makeFrameStub();
    const client = makeClient(frame);
    client.request(embed.ACTIONS.CREATE_CORTEX);
    expect(frame.calls).toEqual([
      {
        msg: { type: 'knirv.forge.request', version: 1, action: 'create-cortex', requestId: REQ_ID },
        origin: FORGE,
      },
    ]);
    expect(frame.calls[0].origin).not.toBe('*');
  });

  test('status request is accepted; unknown action is refused', () => {
    const frame = makeFrameStub();
    const client = makeClient(frame);
    client.request(embed.ACTIONS.STATUS);
    expect(frame.calls[0].msg.action).toBe('status');
    expect(() => embed.buildRequest('export-keys', REQ_ID)).toThrow(/unknown action/);
    expect(() => embed.buildRequest('status', 'x')).toThrow(/bad requestId/);
    expect(() => embed.buildRequest('status', 'has spaces here')).toThrow(/bad requestId/);
  });

  test('a missing frame refuses to send', () => {
    const client = embed.createEmbedClient({ getFrameWindow: () => null, onReply: jest.fn() });
    expect(() => client.request('status')).toThrow(/not loaded/);
  });

  test('a failed postMessage leaves nothing pending', () => {
    const client = embed.createEmbedClient({
      getFrameWindow: () => ({ postMessage() { throw new Error('boom'); } }),
      onReply: jest.fn(),
      makeRequestId: () => REQ_ID,
    });
    expect(() => client.request('status')).toThrow('boom');
    expect(client.pendingCount()).toBe(0);
  });
});

describe('inbound replies', () => {
  test('a reply from the exact origin and the frame window is accepted once', () => {
    const frame = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('create-cortex');
    const ev = { origin: FORGE, source: frame.proxy, data: reply({ status: 'created' }) };
    expect(client.receive(ev)).toBe(true);
    expect(onReply).toHaveBeenCalledWith({ requestId: REQ_ID, action: 'create-cortex', status: 'created' });
    expect(client.pendingCount()).toBe(0);
    // replay of the same reply is ignored
    expect(client.receive(ev)).toBe(false);
    expect(onReply).toHaveBeenCalledTimes(1);
  });

  test.each([
    'https://forge.knirv.com.evil.test',
    'https://evil.forge.knirv.com',
    'http://forge.knirv.com',
    'https://forge.knirv.com:8443',
    'https://FORGE.KNIRV.COM.attacker.example',
    'null',
    '',
    undefined,
  ])('origin %p is refused', (origin) => {
    const frame = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('status');
    expect(client.receive({ origin, source: frame.proxy, data: reply() })).toBe(false);
    expect(onReply).not.toHaveBeenCalled();
    expect(client.pendingCount()).toBe(1);
  });

  test('right origin from a different window is refused', () => {
    const frame = makeFrameStub();
    const other = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('status');
    expect(client.receive({ origin: FORGE, source: other.proxy, data: reply() })).toBe(false);
    expect(client.receive({ origin: FORGE, source: null, data: reply() })).toBe(false);
    expect(onReply).not.toHaveBeenCalled();
  });

  test('an unsolicited requestId is refused', () => {
    const frame = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('status');
    expect(client.receive({ origin: FORGE, source: frame.proxy, data: reply({ requestId: 'req-999999' }) })).toBe(false);
    expect(onReply).not.toHaveBeenCalled();
  });

  test('a reply with extra keys is refused (status only: no cortexId, no contents)', () => {
    const frame = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('create-cortex');
    const extras = [{ cortexId: 'cortex-0001' }, { contents: 'x' }, { ok: true }];
    for (const extra of extras) {
      expect(client.receive({ origin: FORGE, source: frame.proxy, data: reply(extra) })).toBe(false);
    }
    expect(onReply).not.toHaveBeenCalled();
  });

  test.each([
    ['missing status', { status: undefined }],
    ['unknown status', { status: 'cortex-id-000001' }],
    ['wrong type', { type: 'knirv.forge.request' }],
    ['wrong version', { version: 2 }],
    ['string version', { version: '1' }],
  ])('%s is refused', (_label, overrides) => {
    const frame = makeFrameStub();
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    client.request('status');
    const data = reply(overrides);
    if (overrides.status === undefined) delete data.status;
    expect(client.receive({ origin: FORGE, source: frame.proxy, data })).toBe(false);
    expect(onReply).not.toHaveBeenCalled();
  });

  test('non-object data is refused', () => {
    const frame = makeFrameStub();
    const client = makeClient(frame);
    client.request('status');
    for (const data of ['created', null, ['created'], 42]) {
      expect(client.receive({ origin: FORGE, source: frame.proxy, data })).toBe(false);
    }
  });
});

describe('the portal never reads the Forge', () => {
  test('a full request and reply cycle touches only postMessage on the frame', () => {
    const frame = makeFrameStub(); // any property read other than postMessage throws
    const onReply = jest.fn();
    const client = makeClient(frame, onReply);
    expect(() => {
      client.request('create-cortex');
      client.receive({ origin: FORGE, source: frame.proxy, data: reply({ status: 'pending' }) });
      client.receive({ origin: 'https://evil.example', source: frame.proxy, data: reply() });
    }).not.toThrow();
    expect(onReply).toHaveBeenCalledTimes(1);
  });

  test('a stub Forge that answers over postMessage gives the portal a status and nothing else', () => {
    const frame = makeFrameStub();
    const replies = [];
    const client = makeClient(frame, (r) => replies.push(r), () => REQ_ID);
    client.request('status');
    // Stub Forge: answers the posted request with a status-only reply from the approved origin.
    const { msg } = frame.calls[0];
    client.receive({
      origin: FORGE,
      source: frame.proxy,
      data: { type: 'knirv.forge.response', version: 1, requestId: msg.requestId, status: 'none' },
    });
    expect(replies).toEqual([{ requestId: REQ_ID, action: 'status', status: 'none' }]);
    expect(Object.keys(replies[0]).sort()).toEqual(['action', 'requestId', 'status']);
  });
});

describe('netlify.toml header for the embed page', () => {
  const toml = fs.readFileSync(path.join(portalRoot, 'netlify.toml'), 'utf8');
  const block = toml.slice(toml.indexOf('for = "/cortex-forge.html"'));
  const csp = (block.match(/Content-Security-Policy = "([^"]*)"/) || [])[1] || '';
  const directive = (name) => (csp.split(';').map((s) => s.trim()).find((d) => d.startsWith(name + ' ')) || '');

  test('frame-src is exactly the approved Forge origin', () => {
    expect(directive('frame-src')).toBe(`frame-src ${FORGE}`);
  });

  test('script-src is self only, with no unsafe-inline, unsafe-eval or wildcard', () => {
    expect(directive('script-src')).toBe("script-src 'self'");
  });

  test('frame-ancestors does not allow other origins to frame this page', () => {
    expect(directive('frame-ancestors')).toBe("frame-ancestors 'self'");
  });

  test('no wildcard source anywhere in the page CSP', () => {
    expect(csp).not.toMatch(/(^|\s)\*(\s|;|$)/);
    expect(csp).not.toMatch(/https:(\s|;|$)/);
  });
});

describe('cortex-forge.html', () => {
  const html = fs.readFileSync(path.join(portalRoot, 'cortex-forge.html'), 'utf8');

  test('has no inline script (CSP script-src self only)', () => {
    const scripts = html.match(/<script\b[^>]*>/gi) || [];
    for (const tag of scripts) {
      expect(tag).toMatch(/\bsrc="/);
    }
  });

  test('iframe loads the approved Forge origin and is not sandboxed', () => {
    const iframe = html.match(/<iframe[\s\S]*?<\/iframe>/i)[0];
    expect(iframe).toMatch(/src="https:\/\/forge\.knirv\.com\/"/);
    expect(iframe).not.toMatch(/sandbox=/);
  });
});

describe('page wiring (jsdom)', () => {
  const html = fs.readFileSync(path.join(portalRoot, 'cortex-forge.html'), 'utf8');
  const embedSrc = fs.readFileSync(path.join(portalRoot, 'js/cortex-forge-embed.js'), 'utf8');
  const pageSrc = fs.readFileSync(path.join(portalRoot, 'js/cortex-forge-page.js'), 'utf8');

  async function load() {
    const dom = new JSDOM(html.replace(/<script[^>]*><\/script>/g, ''), {
      url: 'https://developer.knirv.example/cortex-forge.html',
      runScripts: 'outside-only',
    });
    const w = dom.window;
    w.eval(embedSrc);
    w.eval(pageSrc);
    // The page wires up on DOMContentLoaded; wait for it before the test clicks anything.
    if (w.document.readyState === 'loading') {
      await new Promise((resolve) => w.document.addEventListener('DOMContentLoaded', resolve));
    }
    const frameEl = w.document.getElementById('cf-frame');
    const stub = makeFrameStub();
    Object.defineProperty(frameEl, 'contentWindow', { get: () => stub.proxy });
    // A plain Event with the three fields set. jsdom's MessageEvent would convert `source`
    // through its own webidl check, which reads the frame object and trips the Proxy guard.
    const send = (origin, source, data) => {
      const ev = new w.Event('message');
      Object.defineProperties(ev, {
        origin: { value: origin },
        source: { value: source },
        data: { value: data },
      });
      w.dispatchEvent(ev);
    };
    return { w, stub, send, doc: w.document };
  }

  test('create button posts create-cortex to the exact origin, and a valid reply updates the line', async () => {
    const { w, stub, send, doc } = await load();
    doc.getElementById('cf-create').click();
    expect(stub.calls).toHaveLength(1);
    expect(stub.calls[0].origin).toBe(FORGE);
    expect(stub.calls[0].msg.action).toBe('create-cortex');
    const id = stub.calls[0].msg.requestId;
    send(FORGE, stub.proxy, { type: 'knirv.forge.response', version: 1, requestId: id, status: 'created' });
    expect(doc.getElementById('cf-status-line').textContent).toBe('Cortex created.');
    w.close();
  });

  test('a reply from another origin leaves the line unchanged', async () => {
    const { w, stub, send, doc } = await load();
    doc.getElementById('cf-status').click();
    const id = stub.calls[0].msg.requestId;
    const before = doc.getElementById('cf-status-line').textContent;
    send('https://forge.knirv.com.evil.test', stub.proxy,
      { type: 'knirv.forge.response', version: 1, requestId: id, status: 'created' });
    expect(doc.getElementById('cf-status-line').textContent).toBe(before);
    w.close();
  });
});
