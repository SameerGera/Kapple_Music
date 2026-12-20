// Regression tests for the non-destructive Now Playing overlay, rapid track switches,
// capability-checked warmed sessions, and DirectPlay/VLC race guards.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import path from 'node:path';
import vm from 'node:vm';

const dir = path.dirname(fileURLToPath(import.meta.url));
const PB = readFileSync(path.join(dir, '..', '..', 'src', 'engine-playback.js'), 'utf8');

function extractSlice(src, startMarker, endMarker) {
    const start = src.indexOf(startMarker);
    const end = src.indexOf(endMarker, start);
    assert.ok(start !== -1, `missing ${startMarker}`);
    assert.ok(end !== -1 && end > start, `missing ${endMarker}`);
    return src.slice(start, end);
}

class FakeEl {
    constructor(tag) {
        this.tagName = tag.toUpperCase();
        this.id = '';
        this.children = [];
        this.parentNode = null;
        this.dataset = {};
        this.attributes = new Map();
        this.style = {
            position: '',
            cssText: '',
            display: '',
            removeProperty(k) { delete this[k]; },
        };
        this._text = '';
        this._src = '';
    }
    get textContent() { return this._text; }
    set textContent(v) { this._text = String(v); }
    get src() { return this._src; }
    set src(v) { this._src = String(v); this.attributes.set('src', String(v)); }
    getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; }
    setAttribute(k, v) { this.attributes.set(k, String(v)); }
    removeAttribute(k) { this.attributes.delete(k); if (k === 'src') this._src = ''; }
    append(...nodes) { for (const n of nodes) this.appendChild(n); }
    appendChild(node) {
        node.parentNode = this;
        this.children.push(node);
        return node;
    }
    remove() {
        if (!this.parentNode) return;
        const i = this.parentNode.children.indexOf(this);
        if (i >= 0) this.parentNode.children.splice(i, 1);
        this.parentNode = null;
    }
    querySelector(sel) {
        const m = sel.match(/^\[data-role="([^"]+)"\]$/);
        if (!m) return null;
        const want = m[1];
        const walk = (node) => {
            for (const c of node.children) {
                if (c.dataset?.role === want) return c;
                const hit = walk(c);
                if (hit) return hit;
            }
            return null;
        };
        return walk(this);
    }
}

function makeOverlayEnv({ pathname = '/us/playlist/top/pl.123' } = {}) {
    const lcd = new FakeEl('div');
    lcd.style.position = 'static';
    // Simulate Apple Music's Svelte-owned marquee nodes and <picture><source srcset>.
    const artistNode = { nodeType: 3, data: 'Green Day' };
    const sepNode = { nodeType: 3, data: ' — ' };
    const albumNode = { nodeType: 3, data: 'American Idiot' };
    const titleNode = { nodeType: 3, data: 'American Idiot' };
    const sourceEl = { srcset: 'https://img.example/american-idiot-600.jpg' };
    const nativeImg = { src: 'https://img.example/american-idiot-300.jpg' };

    const mprisCalls = [];
    const fetchCalls = [];
    const timers = new Map();
    let nextTimer = 1;

    const document = {
        createElement: (tag) => new FakeEl(tag),
        getElementById(id) {
            const walk = (n) => {
                if (n.id === id) return n;
                for (const c of n.children) {
                    const hit = walk(c);
                    if (hit) return hit;
                }
                return null;
            };
            return walk(lcd);
        },
        querySelector(sel) {
            if (sel.includes('.web-chrome-playback-lcd')) return lcd;
            if (sel.includes('.headings__metadata')) return { textContent: 'Wrong Page Artist' };
            if (sel.includes('.artwork-component')) return { currentSrc: 'https://img.example/wrong-page-cover.jpg' };
            return null;
        },
    };

    const window = {
        getComputedStyle: (el) => ({ position: el.style.position || 'static' }),
        kappleBridge: { mprisUpdate: (payload) => mprisCalls.push(payload) },
        _kappleSmartCache: { cancelBrowseWarm() {} },
    };

    const ctx = {
        document,
        window,
        location: { pathname },
        ENGINE: 'https://127.0.0.1:20025',
        fetch: (url, opts) => { fetchCalls.push({ url, opts }); return Promise.resolve({ ok: true }); },
        setTimeout: (fn, ms) => { const id = nextTimer++; timers.set(id, { fn, ms }); return id; },
        clearTimeout: (id) => { timers.delete(id); },
        _extractItemId: (it) => it?.id ? String(it.id) : null,
        _numericCatalogId: (v) => {
            if (v == null) return null;
            const s = String(v).replace(/^a\./, '');
            return /^\d{7,12}$/.test(s) ? s : null;
        },
        _vlcLive: true,
        _sessionId: 'sess-prev',
        console: { log() {} },
    };

    const slice = extractSlice(PB, 'let _optimisticNp = null;', 'function _catalogIdFromClick');
    vm.createContext(ctx);
    vm.runInContext(slice, ctx);

    return { ctx, lcd, artistNode, sepNode, albumNode, titleNode, sourceEl, nativeImg, mprisCalls, fetchCalls, timers };
}

test('optimistic Now Playing overlay replaces display cleanly without mutating Apple Music nodes or spamming MPRIS', () => {
    const env = makeOverlayEnv({ pathname: '/us/playlist/punjabi/pl.1' });
    const { ctx, lcd, artistNode, sepNode, albumNode, titleNode, sourceEl, nativeImg, mprisCalls, timers } = env;

    // Switch American Idiot -> Mexico -> Track C rapidly.
    ctx._paintOptimisticNowPlaying({ id: '10000001', title: 'Mexico', artist: 'Karan Aujla', art: 'https://img.example/mexico.jpg' });
    ctx._paintOptimisticNowPlaying({ id: '10000001', title: 'Mexico', artist: 'Karan Aujla', art: 'https://img.example/mexico.jpg' });
    ctx._paintOptimisticNowPlaying({ id: '10000002', title: 'Track C', artist: 'Artist C', art: 'https://img.example/c.jpg' });

    // Framework-owned nodes are never touched — zero splicing or stuck <source srcset>.
    assert.equal(artistNode.data, 'Green Day');
    assert.equal(sepNode.data, ' — ');
    assert.equal(albumNode.data, 'American Idiot');
    assert.equal(titleNode.data, 'American Idiot');
    assert.equal(sourceEl.srcset, 'https://img.example/american-idiot-600.jpg');
    assert.equal(nativeImg.src, 'https://img.example/american-idiot-300.jpg');

    const ov = env.ctx.document.getElementById('kapple-optimistic-lcd');
    assert.ok(ov, 'overlay must be mounted inside LCD');
    assert.equal(ov.querySelector('[data-role="title"]').textContent, 'Track C');
    assert.equal(ov.querySelector('[data-role="artist"]').textContent, 'Artist C');
    assert.equal(ov.querySelector('[data-role="art"]').src, 'https://img.example/c.jpg');
    assert.equal(mprisCalls.length, 2, 'MPRIS emitted once per distinct track ID, not repeated on same track');
    assert.equal(timers.size, 1, 'only one expiry timer may be active');
    assert.equal(lcd.style.position, 'relative');

    // Teardown restores LCD positioning and cancels timer cleanly.
    ctx._clearOptimisticNowPlaying();
    assert.equal(env.ctx.document.getElementById('kapple-optimistic-lcd'), null);
    assert.equal(timers.size, 0);
    assert.equal(lcd.style.position, 'static');
});

test('_rowMetaForSong skips page-level artist and artwork fallbacks outside album routes', () => {
    const playlistEnv = makeOverlayEnv({ pathname: '/us/playlist/mix/pl.9' });
    const row = {
        querySelector(sel) {
            if (sel === 'a[href*="/song/"]') return { textContent: 'Mexico' };
            return null;
        },
    };
    const meta = playlistEnv.ctx._rowMetaForSong('10000001', { target: { closest: () => row } });
    assert.deepEqual({ id: meta.id, title: meta.title, artist: meta.artist, art: meta.art }, {
        id: '10000001', title: 'Mexico', artist: '', art: '',
    });

    const albumEnv = makeOverlayEnv({ pathname: '/us/album/mexico/10000000' });
    const albumMeta = albumEnv.ctx._rowMetaForSong('10000001', { target: { closest: () => row } });
    assert.equal(albumMeta.artist, 'Wrong Page Artist');
    assert.equal(albumMeta.art, 'https://img.example/wrong-page-cover.jpg');
});

test('_beginClickPlayback scopes VLC pause to active sessionId and supports pauseVlc:false', () => {
    const env = makeOverlayEnv();
    env.ctx._beginClickPlayback('10000001', {}, null, { pauseVlc: false });
    assert.equal(env.fetchCalls.length, 0, 'pauseVlc:false must not pause DirectPlay track');

    env.ctx._beginClickPlayback('10000001', {}, null);
    assert.equal(env.fetchCalls.length, 1);
    assert.equal(env.fetchCalls[0].url, 'https://127.0.0.1:20025/api/v1/vlc/pause');
    assert.deepEqual(JSON.parse(env.fetchCalls[0].opts.body), { sessionId: 'sess-prev' });
});

test('_takeWarmedSession rejects capability-mismatched sessions and deletes them', () => {
    const deleted = [];
    const ctx = {
        _nextAlacSession: { adamId: '12345678', sess: { sessionId: 's-lossless', codec: 'alac' }, capsKey: '1:0:0:0' },
        _hoverSessions: new Map([
            ['87654321', { sess: { sessionId: 's-atmos', codec: 'atmos' }, isVideo: false, capsKey: '1:0:1:0' }],
        ]),
        _numericCatalogId: (v) => String(v || '').replace(/^a\./, ''),
        _playbackCaps: () => ({ lossless: true, hiRes: true, atmos: false, video: false }),
        deleteSession: (id) => deleted.push(id),
        console: { log() {} },
    };
    const slice = extractSlice(PB, 'function _capsKey(', 'let _vlcLyricsFreezeTimer');
    vm.createContext(ctx);
    vm.runInContext(slice, ctx);

    assert.equal(ctx._takeWarmedSession('a.12345678'), null, 'lossless pre-warm must not satisfy hi-res');
    assert.equal(ctx._takeWarmedSession('87654321'), null, 'atmos pre-warm must not satisfy hi-res ALAC');
    assert.deepEqual(deleted, ['s-lossless', 's-atmos']);
});

test('engine-playback.js guards DirectPlay, early VLC 409, MV fallback, and badge reset', () => {
    assert.doesNotMatch(PB, /function _setLcdText\(/);
    assert.match(PB, /_beginClickPlayback\(targetSongId, mk, null, \{ pauseVlc: !directAlreadyOwns \}\)/);
    assert.match(PB, /if \(!_kappleInGotoTransition && _vlcLive && _directPlayOwns\(targetSongId\) && !\(_vlcMode && _vlcPollTimer\)\)/);
    assert.match(PB, /if \(earlyResp && \(earlyResp\.ok \|\| earlyResp\.status === 409\)\) return earlyResp;/);
    assert.match(PB, /if \(ctrl\.signal\.aborted \|\| !vlcResp \|\| vlcResp\.status === 409\) return;/);
    assert.match(PB, /if \(String\(pendingId\) === wantNorm\) handleTrackChange\(mk\);/);
    assert.doesNotMatch(PB, /handleTrackChange\(pendingItem\)/);
    assert.match(PB, /_earlyVlcLoadCtrl\.abort\(\)/);
    assert.match(PB, /showQualityBadge\(null\);/);
});
