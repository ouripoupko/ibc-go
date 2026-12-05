// updateAddress and rotateKey sign their transactions with the root key, and
// resolve with the decision. A small server stands in for the node.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { Ibc, addressOf, newP256Key, p256Signer } from '../dist/index.js';

// fakeNode records the last request, answers with an id, and sends the
// decision on the stream.
async function fakeNode() {
  const streams = new Set();
  const node = { got: null };
  const server = http.createServer((req, res) => {
    const url = new URL(req.url, 'http://x');
    if (url.pathname === '/stream') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.write('data: \n\n');
      streams.add(res);
      return;
    }
    let body = '';
    req.on('data', (c) => { body += c; });
    req.on('end', () => {
      const action = url.searchParams.get('action');
      if (action === 'get_frontier') {
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ agentPointers: [], contractPointers: [], sourceHash: `0x${'5'.repeat(64)}` }));
        return;
      }
      node.got = { method: req.method, path: url.pathname, action, body: JSON.parse(body) };
      res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify('0x1d'));
      const event = { request: '0x1d', contract: '0xc', action, reply: true };
      setTimeout(() => { for (const s of streams) s.write(`data: ${JSON.stringify(event)}\n\n`); }, 20);
    });
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  node.url = `http://127.0.0.1:${server.address().port}`;
  node.close = () => {
    for (const s of streams) s.destroy();
    server.closeAllConnections();
    return new Promise((r) => server.close(r));
  };
  return node;
}

async function client(url) {
  const key = await newP256Key();
  const ibc = new Ibc(url, addressOf(key.publicKey));
  ibc.root = p256Signer(key);
  return ibc;
}

function assertTx(got, ibc, kind, body) {
  assert.equal(got.method, 'PUT');
  assert.equal(got.path, `/ibc/app/${ibc.agent}`);
  assert.equal(got.action, kind);
  assert.equal(got.body.tx.kind, kind);
  assert.equal(got.body.tx.contract, '0xc');
  assert.equal(got.body.tx.agent, ibc.agent);
  assert.deepEqual(JSON.parse(got.body.tx.body), body);
  assert.ok(got.body.signature, 'signed');
}

test('updateAddress sends the node its new URL, signed by the root', async () => {
  const node = await fakeNode();
  const ibc = await client(node.url + '/');
  assert.equal(await ibc.updateAddress('0xc'), true);
  assertTx(node.got, ibc, 'update_address', { node: node.url });
  ibc.close();
  await node.close();
});

test('rotateKey names the new node and its key, signed by the root', async () => {
  const node = await fakeNode();
  const ibc = await client(node.url);
  const newKey = '0x00000000000000000000000000000000000000Aa';
  assert.equal(await ibc.rotateKey('0xc', 'https://new.example/', newKey), true);
  assertTx(node.got, ibc, 'rotate_key', { node: 'https://new.example', nodeKey: newKey });
  ibc.close();
  await node.close();
});
