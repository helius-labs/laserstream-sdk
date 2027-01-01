// A connection that delivers nothing to the user still worked, so it must not use up
// maxReconnectAttempts. In-process mock gRPC server. Run: npm run test:reconnect-attempts
const assert = require('assert');
const http2 = require('http2');
const path = require('path');
const protobuf = require('protobufjs');
const { subscribe } = require('../client');

const UNAVAILABLE = '14';
const MAX_ATTEMPTS = 2;

let types;

function grpcFrame(payload) {
  const frame = Buffer.alloc(5 + payload.length);
  frame.writeUInt32BE(payload.length, 1);
  Buffer.from(payload).copy(frame, 5);
  return frame;
}

// Answers every Subscribe with update(request), if any, and then drops the connection.
async function startServer(update) {
  const server = http2.createServer();
  server.subscribes = 0;
  let signalPastLimit;
  server.pastLimit = new Promise((resolve) => { signalPastLimit = resolve; });
  const sockets = new Set();
  server.on('connection', (sock) => {
    sockets.add(sock);
    sock.on('close', () => sockets.delete(sock));
  });
  server.shutdown = () => {
    for (const sock of sockets) sock.destroy();
    server.close();
  };
  server.on('stream', (stream) => {
    let buffered = Buffer.alloc(0);
    let answered = false;
    stream.on('data', (chunk) => {
      buffered = Buffer.concat([buffered, chunk]);
      if (answered || buffered.length < 5 || buffered.length < 5 + buffered.readUInt32BE(1)) return;
      answered = true;
      const request = types.SubscribeRequest.decode(buffered.subarray(5, 5 + buffered.readUInt32BE(1)));
      server.subscribes += 1;
      if (server.subscribes > MAX_ATTEMPTS) signalPastLimit();

      const message = update(request);
      stream.respond({ ':status': 200, 'content-type': 'application/grpc' }, { waitForTrailers: true });
      stream.on('wantTrailers', () => stream.sendTrailers({ 'grpc-status': UNAVAILABLE, 'grpc-message': 'restart' }));
      if (message) stream.end(grpcFrame(types.SubscribeUpdate.encode(message).finish()));
      else stream.end();
    });
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  return server;
}

// Subscribes with a filter that never matches. Resolves with the error that ended the
// stream, or null once the client has reconnected past the limit.
async function run(server, replay) {
  const endpoint = `http://127.0.0.1:${server.address().port}`;
  let signalError;
  const error = new Promise((resolve) => { signalError = resolve; });
  const handle = await subscribe(
    { endpoint, apiKey: '', replay, maxReconnectAttempts: MAX_ATTEMPTS },
    { accounts: { accounts: {} } },
    () => {},
    signalError,
  );
  const result = await Promise.race([error, server.pastLimit.then(() => null)]);
  handle.cancel();
  server.shutdown();
  return result;
}

async function internalSlotUpdatesDoNotUseUpAttempts() {
  const server = await startServer((request) => ({
    filters: [Object.keys(request.slots).find((id) => id.startsWith('__internal_slot_tracker_'))],
    slot: { slot: 1000, status: 1 },
  }));
  assert.strictEqual(await run(server, true), null);
}

async function pingsWithoutReplayDoNotUseUpAttempts() {
  const server = await startServer(() => ({ ping: {} }));
  assert.strictEqual(await run(server, false), null);
}

// Connections that fail without a single message still count towards the limit.
async function failedConnectionsUseUpAttempts() {
  const server = await startServer(() => null);
  const error = await run(server, true);
  assert.match(String(error && error.message), /Connection failed after 2 attempts/);
  assert.strictEqual(server.subscribes, MAX_ATTEMPTS);
}

async function main() {
  // Backstop only: a stream that never signals would otherwise hang the job.
  setTimeout(() => {
    console.error('reconnect-attempts: no signal after 60s');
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

  await Promise.all([
    internalSlotUpdatesDoNotUseUpAttempts(),
    pingsWithoutReplayDoNotUseUpAttempts(),
    failedConnectionsUseUpAttempts(),
  ]);
  console.log('reconnect-attempts: all assertions passed');
  process.exit(0);
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
