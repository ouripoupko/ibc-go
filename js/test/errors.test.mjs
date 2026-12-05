// The node marks a call the contract failed (a revert, a wrong argument, an
// unknown function): an event's error, a read's { error }. The client throws
// on both, and keeps string results. A small server stands in for the node.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { Ibc, addressOf, newP256Key, p256Signer } from '../dist/index.js';

async function fakeNode() {
  const streams = new Set();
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
      const json = (v) => res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(v));
      const fn = (name) => ({ type: 'function', name, inputs: [], outputs: [{ name: '', type: 'string' }], stateMutability: 'nonpayable' });
      if (action === 'get_contract') return json({ id: '0xc', abis: { 'C.sol:C': [fn('good'), fn('bad')] } });
      if (action === 'get_frontier') return json({ agentPointers: [], contractPointers: [], sourceHash: `0x${'5'.repeat(64)}` });
      // The function's name stands for its calldata.
      if (action === 'encode') return json({ data: `0x${Buffer.from(JSON.parse(body).abi.name).toString('hex')}` });
      if (action === 'contract_read') {
        const { method } = JSON.parse(JSON.parse(body).query.body);
        return json(method === 'bad' ? { error: 'bad: unexpected argument "x"' } : 'a string result');
      }
      // contract_write: the id now, the outcome on the stream.
      const { data } = JSON.parse(JSON.parse(body).tx.body);
      const method = Buffer.from(data.slice(2), 'hex').toString();
      const id = `0x${method}`;
      json(id);
      const event = method === 'bad'
        ? { request: id, contract: '0xc', action: 'contract_write', reply: 'execution reverted: bad', error: 'execution reverted: bad' }
        : { request: id, contract: '0xc', action: 'contract_write', reply: 'a string result' };
      setTimeout(() => { for (const s of streams) s.write(`data: ${JSON.stringify(event)}\n\n`); }, 20);
    });
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  return {
    url: `http://127.0.0.1:${server.address().port}`,
    close: () => { for (const s of streams) s.destroy(); server.closeAllConnections(); return new Promise((r) => server.close(r)); },
  };
}

test('a failed call throws; a string result does not', async () => {
  const node = await fakeNode();
  const key = await newP256Key();
  const ibc = new Ibc(node.url, addressOf(key.publicKey));
  ibc.root = p256Signer(key);
  assert.equal(await ibc.read('0xc', 'good'), 'a string result');
  await assert.rejects(ibc.read('0xc', 'bad'), /unexpected argument/);
  assert.equal(await ibc.write('0xc', 'good'), 'a string result');
  await assert.rejects(ibc.write('0xc', 'bad'), /execution reverted: bad/);
  await assert.rejects(ibc.write('0xc', 'nope'), /unknown method "nope"/);
  ibc.close();
  await node.close();
});
