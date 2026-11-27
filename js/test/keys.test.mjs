// Checks that the JavaScript client computes the same digests and addresses
// as the node. The vectors come from Go (identity/vectors_test.go).
//
//   cd js && npm test
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import {
  digestOf, addressOf, fromHex, toHex, newP256Key, p256Signer, sign, signBatch, sourceHashOf, merkleTree, merkleRoot, grantsOf,
} from '../dist/keys.js';

const vectors = JSON.parse(await readFile(new URL('../../identity/testdata/vectors.json', import.meta.url), 'utf8'));

test('EIP-712 digests match the node', () => {
  for (const { type, message, digest } of vectors.messages) {
    assert.equal(toHex(digestOf(type, message)), digest, type);
  }
});

test('source hashes match the node, in any file order', () => {
  for (const { files, hash } of vectors.sources) {
    assert.equal(sourceHashOf(files), hash);
    const reversed = Object.fromEntries(Object.entries(files).reverse());
    assert.equal(sourceHashOf(reversed), hash);
  }
  assert.throws(() => sourceHashOf({}));
});

test('agent addresses match the node, for secp256k1 and P-256 keys', () => {
  for (const { publicKey, address } of vectors.keys) {
    assert.equal(addressOf(fromHex(publicKey)), address);
  }
});

test('a P-256 signer makes envelopes the node can read', async () => {
  const key = await newP256Key();
  const signer = p256Signer(key);
  const message = vectors.messages.find((v) => v.type === 'Query').message;
  const { envelope } = await sign(signer, 'Query', message);
  assert.equal(envelope.scheme, 'p256');
  assert.equal(fromHex(envelope.sig).length, 64);
  assert.equal(envelope.key, toHex(key.publicKey));
  const items = [{ type: 'Query', message }, { type: 'Query', message: { ...message, nonce: 'x' } }, { type: 'Query', message: { ...message, nonce: 'y' } }];
  const batch = await signBatch(signer, items);
  assert.equal(batch.length, 3);
  assert.equal(batch[0].sig, batch[2].sig);
  const root = merkleRoot(digestOf('Query', items[0].message), batch[0].proof);
  items.forEach((item, i) => assert.equal(toHex(merkleRoot(digestOf('Query', item.message), batch[i].proof)), toHex(root)));
  const [single] = await signBatch(signer, [items[0]]);
  assert.equal(single.proof, undefined);
});

test('Merkle trees match the node', () => {
  for (const { leaves, root, proofs } of vectors.trees) {
    const tree = merkleTree(leaves.map(fromHex));
    assert.equal(toHex(tree.root), root);
    assert.deepEqual(tree.proofs, proofs);
    leaves.forEach((leaf, i) => assert.equal(toHex(merkleRoot(fromHex(leaf), proofs[i])), root));
  }
});

test('a consent needs a grant for each function, for deploys, for joins and for leaves', () => {
  const consent = vectors.messages.find((v) => v.type === 'Consent' && v.message.deploy).message;
  const grants = grantsOf(consent, '0x57E3339B18e36035656375139A5e66B19dc7D60d');
  assert.deepEqual(grants.map((g) => [g.kind, g.function]), [['call', 'post(string)'], ['deploy', ''], ['join', ''], ['leave', '']]);
  assert.ok(grants.every((g) => g.sourceHash === consent.sourceHash && g.agent === consent.agent && g.nonce));
});
