// Guards against MusicKit detaching our active AAC MediaSource (removeAttribute('src'))
// and against _triggerDirectPlay premature completion / late NPIDF double-restart races.
//
// Run: node --test electron/test/engine/aac-detach-guard.test.mjs
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import vm from 'node:vm';
import { PLAY_STATE } from '../../src/engine/playstate.js';

const dir = path.dirname(fileURLToPath(import.meta.url));
const PB = readFileSync(path.join(dir, '..', '..', 'src', 'engine-playback.js'), 'utf8');

function extractSlice(src, startMarker, endMarker) {
    const start = src.indexOf(startMarker);
    const end = src.indexOf(endMarker, start);
    assert.ok(start !== -1, `missing ${startMarker}`);
    assert.ok(end !== -1 && end > start, `missing ${endMarker}`);
    return src.slice(start, end);
}

test('blockAppleCDN blocks removeAttribute(src) on our active MediaSource while allowing others', () => {
    const fnSrc = extractSlice(PB, 'function _warnIfOurSourceCleared', '// ── Play proxy');
    let removed = [];
    class HTMLMediaElement {
        constructor(src) { this._src = src; }
        get src() { return this._src; }
        set src(v) { this._src = v; }
        get currentTime() { return 0; }
        set currentTime(_) {}
        get muted() { return false; }
        set muted(_) {}
        setAttribute() {}
    }
    const Element = { prototype: { removeAttribute(name) { removed.push({ el: this, name }); } } };
    const ctx = {
        window: {},
        HTMLMediaElement,
        Element,
        SourceBuffer: { prototype: {} },
        Object,
        Error,
        console: { log() {}, warn() {}, error() {} },
        _activeMs: { readyState: 'open' },
        _ourBlobUrl: 'blob:https://music.apple.com/our-stream',
        _allowCDNTransition: false,
        _kappleInGotoTransition: false,
        _vlcMode: false,
        _engineCaps: { lossless: false },
        _nativeSrcSet: null,
        _nativeCTSet: null,
        _nativeMutedSet: null,
        _guardSourceBufferMethods() {},
    };
    vm.createContext(ctx);
    vm.runInContext(fnSrc + '\nblockAppleCDN();', ctx);

    const mkAudio = new HTMLMediaElement(ctx._ourBlobUrl);
    const probeVid = new HTMLMediaElement('blob:https://music.apple.com/probe');

    Element.prototype.removeAttribute.call(mkAudio, 'src');
    assert.equal(removed.length, 0, 'removeAttribute(src) on active MSE element must be blocked');

    Element.prototype.removeAttribute.call(probeVid, 'src');
    assert.equal(removed.length, 1, 'removeAttribute(src) on unrelated element must still proceed');

    ctx._activeMs.readyState = 'closed';
    Element.prototype.removeAttribute.call(mkAudio, 'src');
    assert.equal(removed.length, 2, 'removeAttribute(src) allowed once MediaSource is closed');
});

test('late NPIDF still confirms direct play after _sessionId arrives, and showModal stays suppressed', () => {
    const confirmSrc = extractSlice(PB, 'function _htcConfirmDirectPlay', '// Discard stale ALAC/AAC pre-warm');
    // Match lines inside _triggerDirectPlay to ensure premature COMPLETE / eager _directPlayAdamId nulling are absent.
    const directSrc = extractSlice(PB, 'async function _triggerDirectPlay', 'function _htcConfirmDirectPlay');
    assert.match(directSrc, /if \(!_directPlayGen\) _directPlayAdamId = null;/, '_directPlayAdamId kept until NPIDF consumes _directPlayGen');
    assert.doesNotMatch(directSrc, /setPlayState\(PLAY_STATE\.COMPLETE/, 'COMPLETE must not fire at sourceopen before pipe pumps');

    const ctx = {
        _directPlayAdamId: '6839623927',
        _directPlayGen: 7,
        _generation: 7,
        _sessionId: 'sess-1',
        _currentAssetId: null,
        _savedAacApiRestore: null,
        _savedGateTracingCleanup: null,
        _externalPlayGateTimer: null,
        _numericCatalogId: (v) => {
            if (v == null) return null;
            const raw = String(v);
            const stripped = raw.startsWith('a.') ? raw.slice(2) : raw;
            return /^\d{7,12}$/.test(stripped) ? stripped : null;
        },
        console: { log() {} },
    };
    vm.createContext(ctx);
    vm.runInContext(confirmSrc, ctx);

    assert.equal(ctx._htcConfirmDirectPlay('6839623927'), true, 'late NPIDF must confirm direct play when _sessionId arrived first');
    assert.equal(ctx._directPlayAdamId, '6839623927', 'confirm flags stay set so a second NPIDF cannot reopen the same track');
    assert.equal(ctx._directPlayGen, 7);
    assert.equal(ctx._htcConfirmDirectPlay('6839623927'), true, 'second NPIDF for the same DirectPlay track still confirms');

    // Verify _inGotoWindow includes live active MSE stream guard.
    const setupSrc = extractSlice(PB, 'const _inGotoWindow =', 'const _isSpuriousDialog =');
    const winCtx = {
        PLAY_STATE,
        performance: { now: () => 50000 },
        _kappleLastGotoMs: 0,
        _playState: PLAY_STATE.COMPLETE,
        _allowCDNTransition: false,
        _ourBlobUrl: 'blob:https://music.apple.com/our-stream',
        _activeMs: { readyState: 'ended' },
        _vlcLive: false,
    };
    vm.createContext(winCtx);
    vm.runInContext(setupSrc + '\nglobalThis.res = _inGotoWindow();', winCtx);
    assert.equal(winCtx.res, true, 'spurious MK error dialogs must remain suppressed while MSE MediaSource is live');
});
