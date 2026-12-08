// OUT_OF_RANGE handling and the intra-slot header, against an in-process mock gRPC server.
// OUT_OF_RANGE ends the stream when the request carried a fromSlot (the caller's, or the
// SDK's resume slot after a reconnect), or with intra-slot updates. Run: npm run test:intra-slot
const assert = require('assert');
const http2 = require('http2');
const path = require('path');
const protobuf = require('protobufjs');
const { subscribe } = require('../client');

const SLOT_TOO_OLD = 'Requested slot 95 is older than the oldest available slot 100. Please request a more recent slot.';
const OUT_OF_RANGE = '11';
const UNAVAILABLE = '14';
const TRACKED_SLOT = 1000;
const FORK_DEPTH_SAFETY_MARGIN = 31; // keep in sync with stream.rs

let types;

function grpcFrame(payload) {
  const frame = Buffer.alloc(5 + payload.length);
  frame.writeUInt32BE(payload.length, 1);
  Buffer.from(payload).copy(frame, 5);
  return frame;
}

// reply(n) describes the nth Subscribe (1-based): { status, slot? }. A slot is sent as
// one update before the status, so the client has a slot to track.
async function startServer(reply = () => ({ status: OUT_OF_RANGE })) {
  const server = http2.createServer();
  server.subscribes = [];
  const waiters = [];
  server.subscribeCount = (n) => new Promise((resolve) => {
    if (server.subscribes.length >= n) resolve();
    else waiters.push({ n, resolve });
  });
  const sockets = new Set();
  server.on('connection', (sock) => {
    sockets.add(sock);
    sock.on('close', () => sockets.delete(sock));
  });
  server.shutdown = () => {
    for (const sock of sockets) sock.destroy();
    server.close();
  };
  server.on('stream', (stream, headers) => {
    let buffered = Buffer.alloc(0);
    let answered = false;
    stream.on('data', (chunk) => {
      buffered = Buffer.concat([buffered, chunk]);
      if (answered || buffered.length < 5 || buffered.length < 5 + buffered.readUInt32BE(1)) return;
      answered = true;
      const request = types.SubscribeRequest.decode(buffered.subarray(5, 5 + buffered.readUInt32BE(1)));
      server.subscribes.push({
        intraSlotUpdates: headers['x-intra-slot-updates'],
        disableArchive: headers['x-disable-geyser-archive'],
        // Decoded defaults live on the prototype, so an own property means fromSlot was sent.
        fromSlot: Object.hasOwn(request, 'fromSlot') ? Number(request.fromSlot) : null,
      });
      for (const w of waiters.filter((w) => server.subscribes.length >= w.n)) w.resolve();

      const { status, slot } = reply(server.subscribes.length);
      const trailers = { 'grpc-status': status, 'grpc-message': encodeURIComponent(status === OUT_OF_RANGE ? SLOT_TOO_OLD : 'restart') };
      if (slot === undefined) {
        stream.respond({ ':status': 200, 'content-type': 'application/grpc', ...trailers }, { endStream: true });
        return;
      }
      stream.respond({ ':status': 200, 'content-type': 'application/grpc' }, { waitForTrailers: true });
      stream.on('wantTrailers', () => stream.sendTrailers(trailers));
      stream.end(grpcFrame(types.SubscribeUpdate.encode({ filters: ['slots'], slot: { slot, status: 1 } }).finish()));
    });
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  return server;
}

function request(fromSlot = 95) {
  return fromSlot === null ? { accounts: { accounts: {} } } : { accounts: { accounts: {} }, fromSlot };
}

// Subscribes and resolves with the first onError, the only one: it fires when the stream gives up.
async function firstError(server, config, req) {
  const endpoint = `http://127.0.0.1:${server.address().port}`;
  let signalError;
  const error = new Promise((resolve) => { signalError = resolve; });
  const handle = await subscribe({ endpoint, apiKey: '', ...config }, req, () => {}, signalError);
  return { handle, error: await error };
}

function assertSlotTooOld(error) {
  assert.match(error.message, /Requested slot 95 is older than the oldest available slot 100/);
}

async function intraSlotSubscriptionSendsTheHeaderAndStopsAtOutOfRange() {
  const server = await startServer();
  const { handle, error } = await firstError(server, { intraSlotUpdates: true }, request());

  assertSlotTooOld(error);
  assert.deepStrictEqual(server.subscribes, [{ intraSlotUpdates: 'true', disableArchive: undefined, fromSlot: 95 }]);
  handle.cancel();
  server.shutdown();
}

// A rejected fromSlot must reach onError, not turn into a stream from the tip.
async function defaultSubscriptionSendsNoHeaderAndStopsAtOutOfRangeFromSlot() {
  const server = await startServer();
  const { handle, error } = await firstError(server, {}, request());

  assertSlotTooOld(error);
  assert.deepStrictEqual(server.subscribes, [{ intraSlotUpdates: undefined, disableArchive: undefined, fromSlot: 95 }]);
  handle.cancel();
  server.shutdown();
}

// A retryable error before any slot is tracked keeps the caller's fromSlot.
async function retryKeepsTheRequestedFromSlot() {
  const server = await startServer((n) => ({ status: n === 1 ? UNAVAILABLE : OUT_OF_RANGE }));
  const { handle, error } = await firstError(server, {}, request());

  assertSlotTooOld(error);
  assert.deepStrictEqual(server.subscribes.map((s) => s.fromSlot), [95, 95]);
  handle.cancel();
  server.shutdown();
}

// The resume slot the SDK picks after a disconnect can fall out of the replay window
// too; resuming at the tip would skip the slots in between, so that is surfaced as well.
async function reconnectStopsAtOutOfRangeResumeSlot() {
  const server = await startServer((n) => (n === 1 ? { status: UNAVAILABLE, slot: TRACKED_SLOT } : { status: OUT_OF_RANGE }));
  const { handle, error } = await firstError(server, {}, request(null));

  assertSlotTooOld(error);
  assert.deepStrictEqual(server.subscribes.map((s) => s.fromSlot), [null, TRACKED_SLOT - FORK_DEPTH_SAFETY_MARGIN]);
  handle.cancel();
  server.shutdown();
}

// Without a fromSlot the request asked for no replay, so OUT_OF_RANGE is retried as before.
async function outOfRangeWithoutFromSlotIsRetried() {
  const server = await startServer();
  const endpoint = `http://127.0.0.1:${server.address().port}`;
  const handle = await subscribe({ endpoint, apiKey: '' }, request(null), () => {}, (e) => assert.fail(e));

  await server.subscribeCount(2);

  assert.deepStrictEqual(server.subscribes.map((s) => s.fromSlot), [null, null]);
  handle.cancel();
  server.shutdown();
}

async function main() {
  // Backstop only: a stream that never signals would otherwise hang the job.
  setTimeout(() => {
    console.error('intra-slot-updates: no signal after 60s');
    process.exit(1);
  }, 60_000).unref();

  const root = await protobuf.load([
    path.join(__dirname, '..', 'proto', 'geyser.proto'),
    path.join(__dirname, '..', 'proto', 'solana-storage.proto'),
  ]);
  types = {
    SubscribeRequest: root.lookupType('geyser.SubscribeRequest'),
    SubscribeUpdate: root.lookupType('geyser.SubscribeUpdate'),
  };

  await intraSlotSubscriptionSendsTheHeaderAndStopsAtOutOfRange();
  await defaultSubscriptionSendsNoHeaderAndStopsAtOutOfRangeFromSlot();
  await retryKeepsTheRequestedFromSlot();
  await reconnectStopsAtOutOfRangeResumeSlot();
  await outOfRangeWithoutFromSlotIsRetried();
  console.log('intra-slot-updates: all assertions passed');
  process.exit(0);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
