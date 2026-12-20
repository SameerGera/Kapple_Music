// Regression tests for cross-album queue transitions, keeping libVLC playback alive
// across MusicKit setQueue replacements, and VLC-GATE album descriptor resolution.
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

test('cross-album _kappleGoto queues only the target album container and checks startWith position', async () => {
    const gotoSrc = extractSlice(
        PB,
        '    async function _kappleGoto(ci, ii) {',
        '    // manual=false → auto-advance',
    );
    const setQueueCalls = [];
    const ctmiCalls = [];
    const playCalls = [];
    const attached = [];
    const mkAudio = { src: 'blob:silent', paused: false, dispatchEvent() {} };
    const mk = {
        queue: {
            items: [{ id: '1111111' }, { id: '1111112' }],
            position: 0,
        },
        nowPlayingItem: { id: '1111111' },
        setQueue: async (desc) => {
            setQueueCalls.push(desc);
            // Simulate MusicKit ignoring startWith and resetting queue head to position 0.
            mk.queue.items = desc.songs.map(id => ({ id }));
            mk.queue.position = 0;
        },
        changeToMediaAtIndex: async (idx) => { ctmiCalls.push(idx); },
        play: async () => { playCalls.push(true); },
    };

    const ctx = {
        mk,
        console: { log() {}, warn() {} },
        performance: { now: () => 100 },
        setTimeout: () => 1,
        clearTimeout() {},
        document: { querySelector: () => mkAudio },
        window: { _kappleVlcMode: false },
        HTMLMediaElement: { prototype: { load() {} } },
        Event: class Event { constructor(type) { this.type = type; } },
        _kappleAdvancing: false,
        _kappleAdvancingTimer: null,
        _kappleTransitioning: false,
        _kappleLastGotoMs: 0,
        _kappleNavInternal: false,
        _kapplePendingCI: -1,
        _kapplePendingII: -1,
        _kappleGotoTarget: null,
        _kappleGotoTargetId: null,
        _kappleInGotoTransition: false,
        _kappleGotoSeq: 0,
        _sessionContainers: [
            { items: ['1111111', '1111112'] },
            { items: ['2222221', '2222222', '2222223'] },
        ],
        _sessionContainerIdx: 0,
        _sessionItemIdx: 0,
        _optimisticNp: null,
        _proxyInstalled: true,
        _vlcMode: true,
        _vlcLive: true,
        _vlcPollTimer: null,
        _allowCDNTransition: false,
        _clickAtMs: 0,
        _directPlayPromise: null,
        _nativeSrcSet: function (v) { this.src = v; },
        _extractItemId: (it) => it?.id ?? null,
        _directPlayOwns: (id) => id === '2222222',
        _isVideoId: () => false,
        sendMprisMetadata() {},
        _beginClickPlayback() {},
        stopVLCPoll() {},
        getMKAudio: () => mkAudio,
        _paintOptimisticNowPlaying() {},
        _triggerDirectPlay: async () => {},
        _flushVlcAudioAttach: (el) => { attached.push(el); return true; },
        _clearAdvancing() { ctx._kappleAdvancing = false; },
        _updateTransportButtons() {},
    };
    vm.createContext(ctx);
    vm.runInContext(`${gotoSrc}\nglobalThis.goto = _kappleGoto;`, ctx);

    await ctx.goto(1, 1);

    assert.equal(setQueueCalls.length, 1);
    assert.deepEqual(
        JSON.parse(JSON.stringify(setQueueCalls[0])),
        { songs: ['2222221', '2222222', '2222223'], startWith: { id: '2222222' } },
        'must queue only target album B (not concatenated A+B)',
    );
    assert.deepEqual(ctmiCalls, [1], 'must move to track index 1 when MK resets queue position to 0');
    assert.deepEqual(playCalls, [], 'should not call play() on index 0 after ctmi(1) takes over');
    assert.equal(ctx._allowCDNTransition, true, 'CDN gate stays open until NPIDF arrives');
    assert.equal(ctx._kappleInGotoTransition, true, 'goto transition stays active until NPIDF clears it');
    assert.equal(attached.length, 0, 'do not re-attach blocking mkAudio overrides before NPIDF settles');
});

test('cross-album _kappleGoto recovers VLC audio attach cleanly when mk.setQueue rejects', async () => {
    const gotoSrc = extractSlice(
        PB,
        '    async function _kappleGoto(ci, ii) {',
        '    // manual=false → auto-advance',
    );
    const playCalls = [];
    const attached = [];
    const mkAudio = { src: '', paused: true, dispatchEvent() {} };
    const mk = {
        queue: { items: [{ id: '1111111' }], position: 0 },
        nowPlayingItem: { id: '1111111' },
        setQueue: async () => { throw new Error('network error'); },
        changeToMediaAtIndex: async () => {},
        play: async () => { playCalls.push(true); },
    };

    const ctx = {
        mk,
        console: { log() {}, warn() {} },
        performance: { now: () => 100 },
        setTimeout: () => 1,
        clearTimeout() {},
        document: { querySelector: () => mkAudio },
        window: { _kappleVlcMode: false },
        HTMLMediaElement: { prototype: { load() {} } },
        Event: class Event { constructor(type) { this.type = type; } },
        _kappleAdvancing: false,
        _kappleAdvancingTimer: null,
        _kappleTransitioning: false,
        _kappleLastGotoMs: 0,
        _kappleNavInternal: false,
        _kapplePendingCI: -1,
        _kapplePendingII: -1,
        _kappleGotoTarget: null,
        _kappleGotoTargetId: null,
        _kappleInGotoTransition: false,
        _kappleGotoSeq: 0,
        _sessionContainers: [
            { items: ['1111111'] },
            { items: ['2222221', '2222222'] },
        ],
        _sessionContainerIdx: 0,
        _sessionItemIdx: 0,
        _optimisticNp: null,
        _proxyInstalled: true,
        _vlcMode: false,
        _vlcLive: true,
        _vlcPollTimer: null,
        _allowCDNTransition: false,
        _clickAtMs: 0,
        _directPlayPromise: null,
        _nativeSrcSet: function (v) { this.src = v; },
        _extractItemId: (it) => it?.id ?? null,
        _directPlayOwns: (id) => id === '2222221',
        _isVideoId: () => false,
        sendMprisMetadata() {},
        _beginClickPlayback() {},
        stopVLCPoll() {},
        getMKAudio: () => mkAudio,
        _paintOptimisticNowPlaying() {},
        _triggerDirectPlay: async () => {},
        _flushVlcAudioAttach: (el) => { attached.push(el); return true; },
        _clearAdvancing() { ctx._kappleAdvancing = false; },
        _updateTransportButtons() {},
    };
    vm.createContext(ctx);
    vm.runInContext(`${gotoSrc}\nglobalThis.goto = _kappleGoto;`, ctx);

    await ctx.goto(1, 0);

    assert.deepEqual(playCalls, [], 'must not call mk.play() on the old album queue after setQueue rejects');
    assert.equal(ctx._kappleInGotoTransition, false);
    assert.equal(ctx._allowCDNTransition, false);
    assert.equal(attached.length, 1, 'must re-attach live VLC audio overrides and poll so playback hangs in there');
});

test('_isAlbumQueueDesc and _resolveAlbumTrackIds resolve library, catalog, and url album descriptors', async () => {
    const helperSrc = extractSlice(
        PB,
        '    function _isAlbumQueueDesc(desc) {',
        '    // Grey out next/previous transport buttons',
    );
    const ctx = {
        ENGINE: 'https://127.0.0.1:20025',
        _pendingExternalClickCatalogId: null,
        _normalizeStartId: (d) => {
            const raw = d?.startWith?.id;
            if (!raw) return null;
            const s = raw.startsWith('a.') ? raw.slice(2) : raw;
            return /^\d{6,}$/.test(s) ? s : null;
        },
        fetch: async (url) => {
            if (url.includes('/library/albums/l.abc/tracks')) {
                return {
                    ok: true,
                    json: async () => ({
                        tracks: [
                            { lid: 'i.1', cid: '3333331' },
                            { lid: 'i.2', cid: '3333332' },
                        ],
                    }),
                };
            }
            return { ok: true, json: async () => ({}) };
        },
        setTimeout,
    };
    vm.createContext(ctx);
    vm.runInContext(`${helperSrc}\nglobalThis.isAlbum = _isAlbumQueueDesc;\nglobalThis.resolve = _resolveAlbumTrackIds;`, ctx);

    const mkInst = {
        storefrontId: 'in',
        api: {
            music: async (endpoint) => {
                if (endpoint === '/v1/catalog/in/albums/4444444/tracks') {
                    return { data: { data: [{ id: '5555551' }, { id: '5555552' }] } };
                }
                return { data: { data: [] } };
            },
        },
    };

    assert.equal(ctx.isAlbum({ albums: ['l.abc'] }), true);
    assert.equal(ctx.isAlbum({ album: '4444444' }), true);
    assert.equal(ctx.isAlbum({ url: '/in/album/mexico/4444444', startWith: { id: '5555552', type: 'songs' } }), true);
    assert.equal(ctx.isAlbum({ stationId: 'ra.123' }), false);

    const libRes = await ctx.resolve({ albums: ['l.abc'], startWith: { id: 'i.2' } }, mkInst);
    assert.deepEqual(JSON.parse(JSON.stringify(libRes)), { ids: ['3333331', '3333332'], startId: '3333332' });

    const catRes = await ctx.resolve({ album: '4444444' }, mkInst);
    assert.deepEqual(JSON.parse(JSON.stringify(catRes)), { ids: ['5555551', '5555552'], startId: '5555551' });

    const urlRes = await ctx.resolve({ url: '/in/album/mexico/4444444', startWith: { id: 'a.5555552', type: 'songs' } }, mkInst);
    assert.deepEqual(JSON.parse(JSON.stringify(urlRes)), { ids: ['5555551', '5555552'], startId: '5555552' });
});

test('cross-album guards prevent teardown pause, stale recovery, premature CDN close, and VLC-GATE stall', () => {
    assert.doesNotMatch(PB, /_sessionFlatIds\(/, '_kappleGoto must not concatenate all prior albums');
    assert.match(PB, /if \(!_kappleInGotoTransition\) _allowCDNTransition = false;/);
    assert.match(PB, /if \(!_kappleInGotoTransition && \(_allowCDNTransition \|\| _mkApiSaved\)\)/);
    assert.match(PB, /if \(_kappleInGotoTransition \|\| _allowCDNTransition\) return; \/\/ owned cross-album transition already in flight/);
    assert.match(PB, /if \(_kappleInGotoTransition \|\| _kappleGotoTarget !== null \|\| _allowCDNTransition\) return;/);
    assert.match(PB, /playbackStateDidChange → paused suppressed during transition\/load/);
    assert.match(PB, /if \(_isAlbumQueueDesc\(desc\)\)/);
    assert.match(PB, /Keep _allowCDNTransition open until handleTrackChange closes it on NPIDF/);
});

test('_flushVlcAudioAttach only attaches when the live session matches and is not aborted', () => {
    const helperSrc = extractSlice(PB, 'function _flushVlcAudioAttach(el) {', 'let _mkApiSaved = null;');
    const calls = [];
    const ctx = {
        _vlcAudioAttach: null,
        _vlcLive: true,
        _sessionId: 'sess-b',
        getMKAudio: () => ({ tag: 'AUDIO' }),
    };
    vm.createContext(ctx);
    vm.runInContext(`${helperSrc}\nglobalThis.flush = _flushVlcAudioAttach;`, ctx);

    ctx._vlcAudioAttach = { sessionId: 'sess-a', ctrl: { signal: { aborted: false } }, pending: true, attach: (el) => calls.push(el) };
    assert.equal(ctx.flush(), false);
    assert.equal(calls.length, 0);

    ctx._vlcAudioAttach = { sessionId: 'sess-b', ctrl: { signal: { aborted: true } }, pending: true, attach: (el) => calls.push(el) };
    assert.equal(ctx.flush(), false);
    assert.equal(calls.length, 0);

    ctx._vlcAudioAttach = { sessionId: 'sess-b', ctrl: { signal: { aborted: false } }, pending: true, attach: (el) => calls.push(el) };
    assert.equal(ctx.flush(), true);
    assert.equal(ctx._vlcAudioAttach.pending, false);
    assert.equal(calls.length, 1);
});
