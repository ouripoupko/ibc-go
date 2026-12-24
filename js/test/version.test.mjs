// A node serves clients of any API version from its minApiVersion to its
// apiVersion: a client accepts a node of its own version or newer that still
// serves it.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { API_VERSION, MIN_API_VERSION, servesClient } from '../dist/index.js';

test('servesClient accepts a node whose range holds this client', () => {
  assert.ok(MIN_API_VERSION <= API_VERSION);
  assert.ok(servesClient(API_VERSION, MIN_API_VERSION));
  assert.ok(servesClient(API_VERSION));                       // a node that reports no minimum serves its version only
  assert.ok(servesClient(API_VERSION + 2, API_VERSION - 1));  // a newer node that still serves this client
  assert.ok(!servesClient(API_VERSION - 1));                  // an older node may lack what the client calls
  assert.ok(!servesClient(API_VERSION + 1));                  // a newer node that serves only its own version
  assert.ok(!servesClient(API_VERSION + 2, API_VERSION + 1)); // a newer node that no longer serves this client
  assert.ok(!servesClient(undefined));
  assert.ok(!servesClient('3'));
  assert.ok(!servesClient(API_VERSION + 0.5, 1));
});

// A deploy names the protocol version its rules are: the newest the node
// runs, or none for a node from before versions (which runs version 1).
test('a deploy body names the node\'s protocol version', async () => {
  const { Ibc } = await import('../dist/index.js');
  const input = { name: 'n', contract: 'C', code: '0x00', args: '0x', abis: { C: [] }, membership: [], source: {}, compiler: {} };
  const ibc = new Ibc('http://node.example', '0x0000000000000000000000000000000000000001');
  assert.equal((await ibc.deployBody(input)).protocolVersion, undefined);
  ibc.protocolVersion = 1;
  assert.equal((await ibc.deployBody(input)).protocolVersion, 1);
  assert.equal((await ibc.deployBody({ ...input, protocolVersion: 2 })).protocolVersion, 2);
});
