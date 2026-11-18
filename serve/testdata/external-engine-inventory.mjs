// Inert source journey: the generated JavaScript router client watches the
// actual native router's offers until the lent engine appears.
// Arguments: router endpoint, engine kind, router client module path.
import assert from 'node:assert/strict';
import net from 'node:net';
import {pathToFileURL} from 'node:url';

const [endpoint, kind, module] = process.argv.slice(2);
const {RouterClient} = await import(pathToFileURL(module));
const client = new RouterClient({exchangeFrame(frame) {
  return new Promise((resolve, reject) => {
    const socket = net.createConnection(endpoint);
    let pending = Buffer.alloc(0), done = false;
    socket.setTimeout(35000, () => socket.destroy(new Error('fixture router deadline')));
    socket.on('error', reject);
    socket.on('connect', () => {
      const header = Buffer.alloc(4); header.writeUInt32BE(frame.length);
      socket.write(Buffer.concat([header, Buffer.from(frame)]));
    });
    socket.on('data', chunk => {
      pending = Buffer.concat([pending, chunk]);
      if (pending.length < 4) return;
      const length = pending.readUInt32BE(0);
      if (length > 1048576) return socket.destroy(new Error('fixture frame bound'));
      if (pending.length >= length + 4 && !done) {
        done = true; resolve(new Uint8Array(pending.subarray(4, length + 4))); socket.destroy();
      }
    });
    socket.on('close', () => { if (!done) reject(new Error('fixture router closed')); });
  });
}});
const request = {profile: 'chat', placement: 'local', reserve: 4096n, fresh: false};
const before = await client.offer(request);
assert.equal(before.outcome, 'offered');
assert.equal(before.offers.length, 0);
let {cursor} = await client.observeOffer(request, '', 0n);
console.log('inventory-watching');
for (;;) {
  const answer = await client.observeOffer(request, cursor, 30000n);
  assert.equal(answer.outcome, 'offered');
  if (answer.offers.some(offer => offer.servers.includes(kind))) break;
  cursor = answer.cursor;
}
const after = await client.offer(request);
assert.ok(after.offers.some(offer => offer.servers.includes(kind)));
console.log(`inventory-sees-${kind}`);
