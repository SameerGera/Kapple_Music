import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import vm from 'node:vm';

const dir = path.dirname(fileURLToPath(import.meta.url));
const offlineHtml = readFileSync(path.join(dir, '..', 'offline.html'), 'utf8');
const mainSrc = readFileSync(path.join(dir, '..', 'main.mjs'), 'utf8');
const pbSrc = readFileSync(path.join(dir, '..', 'src', 'engine-playback.js'), 'utf8');

test('offline.html is branded as Kapple Music with offline player controls', () => {
    assert.match(offlineHtml, /<title>Kapple Music<\/title>/);
    assert.match(offlineHtml, /<h1 id="title">Kapple Music<\/h1>/);
    assert.doesNotMatch(offlineHtml, />Adam</);
    assert.match(offlineHtml, /id="offline-player"/);
    assert.match(offlineHtml, /id="track-list"/);
    assert.match(offlineHtml, /id="audio-el"/);
    assert.match(offlineHtml, /media-src file: blob:;/);
});

test('main.mjs allows downloads:list from offline.html only', () => {
    function extractFn(src, name) {
        const m = new RegExp('function\\s+' + name + '\\s*\\(').exec(src);
        if (!m) throw new Error('function not found: ' + name);
        const open = src.indexOf('{', m.index);
        let depth = 0;
        for (let j = open; j < src.length; j++) {
            const ch = src[j];
            if (ch === '{') depth++;
            else if (ch === '}' && --depth === 0) return src.slice(m.index, j + 1);
        }
        throw new Error('unbalanced braces');
    }
    function extractConst(src, name) {
        const m = new RegExp('const\\s+' + name + '\\s*=').exec(src);
        return src.slice(m.index, src.indexOf('\n', m.index) + 1);
    }
    const mainWc = { id: 'main' }, miniWc = { id: 'mini' };
    const code = `
        const win = { isDestroyed: () => false, webContents: __mainWc };
        const miniWin = { isDestroyed: () => false, webContents: __miniWc };
    `;
    const ctx = { URL, Set, __mainWc: mainWc, __miniWc: miniWc };
    vm.createContext(ctx);
    vm.runInContext(code + extractConst(mainSrc, '_MINI_CHANNELS') + extractFn(mainSrc, '_httpsHost') +
        extractFn(mainSrc, '_senderAllowed') + ';globalThis.f=_senderAllowed;', ctx);
    const ev = (sender, url) => ({ sender, senderFrame: { url } });

    assert.equal(ctx.f(ev(mainWc, 'file:///app/offline.html'), 'downloads:list'), true);
    assert.equal(ctx.f(ev(mainWc, 'file:///app/other.html'), 'downloads:list'), false);
    assert.equal(ctx.f(ev(miniWc, 'file:///app/offline.html'), 'downloads:list'), false);
    assert.equal(ctx.f(ev(mainWc, 'file:///app/offline.html'), 'store:write'), false);
});

test('engine-playback.js prefers Hi-Res ALAC over Atmos unless atmos-enabled is set', () => {
    assert.match(pbSrc, /let _atmosEnabled\s*=\s*false/);
    assert.match(pbSrc, /let _atmosPrefSet\s*=\s*false/);
    assert.match(pbSrc, /function _wantAtmos\(/);
    assert.match(pbSrc, /if \(_atmosPrefSet\) return _atmosEnabled/);
    assert.match(pbSrc, /return _streamingQuality !== 'hi-res-lossless'/);
    assert.match(pbSrc, /atmos: _wantAtmos\(isVideo\)/);
    assert.match(pbSrc, /capabilities: _playbackCaps\(isVideo\)/);
    assert.match(pbSrc, /capabilities: _playbackCaps\(false\)/);
});

test('VLC-GATE mute is safe when getMKAudio() returns null', () => {
    assert.match(pbSrc, /function _muteMKAudio\(/);
    assert.match(pbSrc, /const mkAudio = getMKAudio\(\);\s*if \(mkAudio && _nativeMutedSet\)/);
    assert.match(pbSrc, /_muteMKAudio\(\);/);
    assert.doesNotMatch(pbSrc, /_nativeMutedSet\.call\(getMKAudio\(\), true\)/);

    const getMKAudio = () => null;
    const _nativeMutedSet = function () { throw new TypeError('Illegal invocation'); };
    const _muteMKAudio = () => {
        try {
            const mkAudio = getMKAudio();
            if (mkAudio && _nativeMutedSet) _nativeMutedSet.call(mkAudio, true);
        } catch (_) {}
    };
    assert.doesNotThrow(() => _muteMKAudio());
});

test('quality badge uses the engine session sampleRate and bitDepth', () => {
    assert.match(pbSrc, /function _fmtQualityDetail\(sampleRate, bitDepth\)/);
    assert.match(pbSrc, /\$\{bitDepth\}-bit/);
    assert.match(pbSrc, /sampleRate > 48000/);
    assert.match(pbSrc, /showQualityBadge\(sess\.codec, sess\.sampleRate, sess\.bitDepth, sess\.spatialAudio\)/);
    assert.doesNotMatch(pbSrc, /_qualityBadgeInfo\.sampleRate \?\? 44100/);
    assert.doesNotMatch(pbSrc, /bitDepth && bitDepth > 16 \? `\$\{bitDepth\}-bit ` : ''/);
});

test('hover pre-warm debounce is 150ms and clicks start playback immediately', () => {
    assert.match(pbSrc, /const HOVER_INTENT_MS = 150/);
    assert.match(pbSrc, /function _speculativeOpen\(/);
    assert.match(pbSrc, /_triggerDirectPlay\(_pendingExternalClickCatalogId, mk\)/);
    assert.match(pbSrc, /_triggerDirectPlay\(String\(targetSongId\), mk\)/);
});

test('direct play keeps NPIDF confirm flags and starts ALAC without waiting for NPIDF', () => {
    const start = pbSrc.indexOf('async function _triggerDirectPlay');
    const end = pbSrc.indexOf('function _htcConfirmDirectPlay');
    const directSrc = pbSrc.slice(start, end);
    const resetAt = directSrc.indexOf('_resetPlaybackState()');
    const flagsAt = directSrc.indexOf('_directPlayAdamId = adamId');
    assert.ok(resetAt >= 0 && flagsAt > resetAt, 'DirectPlay flags must be set after reset');
    assert.match(directSrc, /await _setupVLCPath\(mkAudio, sess, adamId, _abortCtrl, t0\)/);
    assert.match(directSrc, /if \(sess\.codec !== 'aac'\)/);
    assert.doesNotMatch(directSrc, /ALAC\/Atmos sessions are kept for NPIDF/);
});

test('streaming quality prefs load before the first playback session', () => {
    assert.match(pbSrc, /const p = await window\.kappleBridge\?\.getPrefs\(\) \?\? \{\}/);
});

test('skip uses the live MusicKit queue and DirectPlay reuses a pre-warmed session', () => {
    assert.match(pbSrc, /function _syncQueueContainer\(mk\)/);
    assert.match(pbSrc, /_syncQueueContainer\(mk\);/);
    assert.match(pbSrc, /_sessionContainerIdx = ci;\n        _sessionItemIdx = ii;/);
    assert.match(pbSrc, /function _takeWarmedSession\(adamId\)/);
    assert.match(pbSrc, /let sess = _takeWarmedSession\(adamId\);/);
    assert.match(pbSrc, /early VLC load/);
    assert.match(pbSrc, /_earlyVlcSession && _earlyVlcSession === _sessionId/);
    assert.match(pbSrc, /no audio element for \$\{adamId\}/);
    assert.match(pbSrc, /function _numericCatalogId\(itemOrId\)/);
    assert.match(pbSrc, /Keep the confirm flags until the next reset/);
    assert.match(pbSrc, /DirectPlay already owns/);
    assert.match(pbSrc, /MusicKit still needs a/);
    assert.match(pbSrc, /already opening \$\{adamId\}/);
    assert.match(pbSrc, /function _catalogIdFromClick\(e\)/);
    assert.match(pbSrc, /track-list-item/);
    assert.match(pbSrc, /setQueue — DirectPlay owns/);
    assert.match(pbSrc, /vlc\/click-owned/);
    assert.match(pbSrc, /expanded click queue to/);
    assert.match(pbSrc, /const seedIds = pageIds.includes\(ownedId\) \? pageIds : \[ownedId\];/);
});

test('vision-glass.js hides floating navigation in fullscreen and modal modes', () => {
    const vgSrc = readFileSync(path.join(dir, '..', 'src', 'vision-glass.js'), 'utf8');
    assert.match(vgSrc, /:fullscreen #kapple-sidebar-floating-nav/);
    assert.match(vgSrc, /body:has\(amp-playback-controls-exit\)/);
    assert.match(vgSrc, /body:has\(amp-window-takeover\)/);
    assert.match(vgSrc, /body:has\(\[data-testid="lyrics-fullscreen-modal"\]\)/);
    assert.match(vgSrc, /body\.kapple-fullscreen #kapple-sidebar-floating-nav\s*\{[^}]*display:\s*none\s*!important/);
    assert.match(vgSrc, /document\.addEventListener\('fullscreenchange'/);
    assert.match(vgSrc, /document\.elementsFromPoint/);
    assert.match(vgSrc, /floatingNav\.style\.setProperty\('display',\s*'none',\s*'important'\)/);
});

test('engine-playback.js makeRow safely handles string and Node values', () => {
    assert.match(pbSrc, /typeof val === 'string'/);
    assert.match(pbSrc, /function _buildUpdatesSection\(\)/);
    assert.match(pbSrc, /dlg\.appendChild\(buildAccountSection/);
    assert.match(pbSrc, /dlg\.appendChild\(_buildUpdatesSection\(\)\)/);
    assert.match(pbSrc, /dlg\.appendChild\(_buildEngineStatusSection/);
});
