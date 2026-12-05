// Keys and signatures for ibc clients, in browsers and Node.js 20+.
//
// An agent has two keys: its root key on the user's device (a passkey), which
// signs registrations, consents, grants and transactions; and its node's key,
// which signs transactions silently under grants from the root. Apps get a key of
// their own in the browser, which the node knows from the user's consent.
// Every message is signed as its EIP-712 digest, inside an envelope that
// carries the public key. See docs/keys.md; the Go side is package identity.
//
// A signer is any object with signDigest(digest, about) -> envelope, where
// `about` says what is signed, for pages that show it. This module makes two:
//   - passkeySigner: a passkey (WebAuthn): asks the user, in the browser;
//   - p256Signer: a WebCrypto P-256 key: signs silently (app keys, tools).

import { keccak_256 } from './vendor/noble-hashes/sha3.js';

/** A hex string, with 0x. */
export type Hex = string;
/** An agent id or node key: a checksummed address. */
export type Address = string;

export const DOMAIN = { name: 'ibc', version: '1' } as const;

/** The structs a transaction's layers are made of (see Transaction). */
type Layer = 'Contract' | 'Method' | 'Data';

interface Field {
  name: string;
  type: 'string' | 'address' | 'bytes' | 'uint64' | 'bytes32' | 'bool' | 'string[]' | 'bytes32[]' | Layer;
}

// A transaction's layers: each struct holds the hash of the one below, and a
// salt, so that the agent can show one layer and keep the ones below hidden.
const LAYERS = {
  Contract: [
    { name: 'salt', type: 'bytes32' },
    { name: 'sourceHash', type: 'bytes32' },
    { name: 'id', type: 'string' },
    { name: 'method', type: 'Method' },
  ],
  Method: [
    { name: 'salt', type: 'bytes32' },
    { name: 'selector', type: 'string' },
    { name: 'data', type: 'Data' },
  ],
  Data: [
    { name: 'salt', type: 'bytes32' },
    { name: 'body', type: 'string' },
  ],
} as const satisfies Record<Layer, readonly Field[]>;

// The EIP-712 types; they must match the node's (package identity).
export const TYPES = {
  Transaction: [
    { name: 'agent', type: 'address' },
    { name: 'kind', type: 'string' },
    { name: 'nonce', type: 'string' },
    { name: 'agentPointers', type: 'bytes32[]' },
    { name: 'contractPointers', type: 'bytes32[]' },
    { name: 'contract', type: 'Contract' },
  ],
  Registration: [
    { name: 'agent', type: 'address' },
    { name: 'node', type: 'string' },
    { name: 'nodeKey', type: 'address' },
    { name: 'credential', type: 'bytes' },
    { name: 'nonce', type: 'string' },
  ],
  Query: [
    { name: 'agent', type: 'address' },
    { name: 'action', type: 'string' },
    { name: 'target', type: 'string' },
    { name: 'contract', type: 'string' },
    { name: 'body', type: 'string' },
    { name: 'time', type: 'uint64' },
    { name: 'nonce', type: 'string' },
  ],
  Grant: [
    { name: 'agent', type: 'address' },
    { name: 'nodeKey', type: 'address' },
    { name: 'sourceHash', type: 'bytes32' },
    { name: 'kind', type: 'string' },
    { name: 'function', type: 'string' },
    { name: 'nonce', type: 'string' },
  ],
  Consent: [
    { name: 'agent', type: 'address' },
    { name: 'app', type: 'string' },
    { name: 'appKey', type: 'bytes' },
    { name: 'sourceHash', type: 'bytes32' },
    { name: 'read', type: 'bool' },
    { name: 'public', type: 'bool' },
    { name: 'deploy', type: 'bool' },
    { name: 'join', type: 'bool' },
    { name: 'leave', type: 'bool' },
    { name: 'functions', type: 'string[]' },
    { name: 'nonce', type: 'string' },
  ],
  Device: [
    { name: 'agent', type: 'address' },
    { name: 'app', type: 'string' },
    { name: 'appKey', type: 'bytes' },
    { name: 'nonce', type: 'string' },
  ],
  Publish: [
    { name: 'agent', type: 'address' },
    { name: 'contract', type: 'string' },
    { name: 'public', type: 'bool' },
    { name: 'time', type: 'uint64' },
    { name: 'nonce', type: 'string' },
  ],
} as const satisfies Record<string, readonly Field[]>;

/** The name of a signed message type. */
export type MessageType = keyof typeof TYPES;

/**
 * A transaction, as the node takes it. Its digest (its id) is layered (see
 * docs/keys.md): agent, kind, nonce and the pointers; then the contract
 * (sourceHash, id); then the method (selector); then the data (body). Each
 * hidden layer has a salt. The pointers are the ids of finalized
 * transactions: the agent's own, and the contract's, that no finalized
 * transaction pointed to (the node gives them: get_frontier).
 */
export interface Transaction {
  contract: string; kind: string; agent: Address; nonce: string; body: string;
  agentPointers: Hex[]; contractPointers: Hex[];
  /** The contract's type: the hash of its source (sourceHashOf). */
  sourceHash: Hex;
  /** A call's function selector, as its data starts (0x and 8 hex digits); empty for the other kinds. */
  selector: string;
  salts: { contract: Hex; method: Hex; data: Hex };
}
/** What the node gives for an agent's next transaction in a contract (get_frontier). */
export interface Frontier { agentPointers: Hex[]; contractPointers: Hex[]; sourceHash?: Hex }
export interface Registration { agent: Address; node: string; nodeKey: Address; credential: Hex; nonce: string }
export interface Query {
  agent: Address; action: string; target: string; contract: string; body: string; time: number; nonce: string;
}
/**
 * Lets the agent's node sign one kind of transaction silently, for contracts
 * of one source: a call of one function (by signature), a deploy, a join, or
 * a leave.
 */
export interface Grant {
  agent: Address; nodeKey: Address; sourceHash: Hex; kind: 'call' | 'deploy' | 'join' | 'leave';
  /** For a call: the function's signature, "pay(address,uint256)"; otherwise empty. */
  function: string;
  nonce: string;
}
/** What the agent lets an app do, for contracts of one source; it stays on the agent's node. */
export interface Consent {
  agent: Address; app: string; appKey: Hex; sourceHash: Hex;
  /** Read without asking. */
  read: boolean;
  /** Make the agent's copies of the source's contracts public (public_read), or private, without asking. */
  public: boolean;
  /** Have the node deploy the source, join contracts of it, and leave them, without asking. */
  deploy: boolean; join: boolean; leave: boolean;
  /** Have the node call these functions without asking, by signature. */
  functions: string[];
  nonce: string;
}
export interface Device { agent: Address; app: string; appKey: Hex; nonce: string }
/** Lets anyone read the agent's copy of a contract (public_read), or stops it. */
export interface Publish {
  agent: Address; contract: string; public: boolean;
  /** Unix milliseconds: the node takes only a newer choice than it has. */
  time: number; nonce: string;
}
/** The message of each type. */
export interface Messages {
  Transaction: Transaction; Registration: Registration; Query: Query; Grant: Grant;
  Consent: Consent; Device: Device; Publish: Publish;
}

/** One message to sign, with its type. */
export type Item = { [T in MessageType]: { type: T; message: Messages[T]; label?: string } }[MessageType];
// label, if set, says in words what the message is, for a page to show while
// it is signed (a call's function and values, which its calldata does not
// show); it is not signed.

/** A signature, with the public key and what the node needs to check it. */
export interface Envelope {
  scheme: 'secp256k1-eip712' | 'p256' | 'webauthn';
  key: Hex;
  sig: Hex;
  authenticatorData?: Hex;
  clientDataJSON?: string;
  /**
   * For one signature over several messages: this message's Merkle proof.
   * The key signed the root of the tree of the messages' digests (merkleRoot).
   */
  proof?: Hex[];
}

/** What a signer is asked to sign, for pages that show it to the user. */
export type About = Item | { type: 'Batch'; messages: Item[] };

/** Anything that signs a digest: a passkey, a WebCrypto key. */
export interface Signer {
  scheme: Envelope['scheme'];
  publicKey: Uint8Array;
  signDigest(digest: Uint8Array, about: About): Promise<Envelope>;
}

/** A WebCrypto P-256 key pair; the private key cannot be extracted. */
export interface P256Key {
  privateKey: CryptoKey;
  publicKey: Uint8Array;
}

export const ZERO_ADDRESS: Address = '0x0000000000000000000000000000000000000000';

// Bytes and hex.

export function toHex(bytes: Uint8Array): Hex {
  return '0x' + Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

export function fromHex(hex: Hex): Uint8Array {
  const h = hex.startsWith('0x') ? hex.slice(2) : hex;
  if (h.length % 2 || /[^0-9a-fA-F]/.test(h)) throw new Error(`not hex: ${hex}`);
  return Uint8Array.from(h.match(/../g) ?? [], (b) => parseInt(b, 16));
}

/** Bytes as the Web Crypto and WebAuthn APIs take them. */
const buffer = (b: Uint8Array): Uint8Array<ArrayBuffer> => b as Uint8Array<ArrayBuffer>;

const utf8 = (s: string): Uint8Array => new TextEncoder().encode(s);

function concat(...parts: Uint8Array[]): Uint8Array {
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
  let i = 0;
  for (const p of parts) {
    out.set(p, i);
    i += p.length;
  }
  return out;
}

export const keccak256 = (bytes: Uint8Array): Uint8Array => keccak_256(bytes);

/**
 * A contract's Solidity source: its files, by path ("Main.sol",
 * "lib/Util.sol"). Files import each other by these paths; a contract
 * compiles from its files alone. A path is any non-empty string, as a
 * Solidity source unit name is ("@openzeppelin/contracts/token/ERC20.sol").
 */
export type Sources = Record<string, string>;

/**
 * A contract source's hash, as joins, grants and consents name it: keccak256
 * over the files sorted by path, each as keccak256(path) ‖ keccak256(content)
 * (UTF-8). The same as the node's (identity.SourceHash).
 */
export function sourceHashOf(source: Sources): Hex {
  const utf8 = new TextEncoder();
  const names = Object.keys(source);
  if (names.length === 0) throw new Error('the source has no files');
  for (const name of names) {
    // A lone surrogate would become U+FFFD in UTF-8: another name than the node's.
    if (!name || !isWellFormed(name)) throw new Error(`source file name ${JSON.stringify(name)} is empty or not valid Unicode`);
  }
  // The node's order: by the names' UTF-8 bytes (JavaScript's sort compares UTF-16 code units).
  const bytes = new Map(names.map((n) => [n, utf8.encode(n)]));
  const paths = names.sort((a, b) => compareBytes(bytes.get(a)!, bytes.get(b)!));
  const all = new Uint8Array(64 * paths.length);
  paths.forEach((path, i) => {
    all.set(keccak256(utf8.encode(path)), 64 * i);
    all.set(keccak256(utf8.encode(source[path])), 64 * i + 32);
  });
  return toHex(keccak256(all));
}

/** Whether a string has no lone surrogate (String.prototype.isWellFormed, where it exists). */
function isWellFormed(s: string): boolean {
  return !/[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/.test(s);
}

/** Orders byte strings as unsigned bytes, as Go's string comparison does. */
function compareBytes(a: Uint8Array, b: Uint8Array): number {
  const n = Math.min(a.length, b.length);
  for (let i = 0; i < n; i++) if (a[i] !== b[i]) return a[i] - b[i];
  return a.length - b.length;
}

/** A function signature's selector ("pay(address,uint256)" -> 4 bytes, hex): how calldata starts. */
export const selectorOf = (signature: string): Hex => toHex(keccak256(new TextEncoder().encode(signature)).slice(0, 4));

/** A random salt: 32 bytes, hex. */
export function salt(): Hex {
  const bytes = new Uint8Array(32);
  crypto.getRandomValues(bytes);
  return toHex(bytes);
}

/**
 * A transaction of the agent, with its layers filled: the frontier's
 * pointers, the source hash (a deploy's and a join's from the body, the
 * others' from the frontier), a call's selector, random salts and nonce.
 * body is the JSON text of the kind's body.
 */
export function newTransaction({ contract, kind, agent, body }:
  { contract: string; kind: string; agent: Address; body: string }, frontier: Frontier): Transaction {
  const parsed = JSON.parse(body) as { data?: string; source?: Sources; sourceHash?: Hex };
  const sourceHash = kind === 'deploy' ? sourceHashOf(parsed.source ?? {})
    : kind === 'join' ? parsed.sourceHash : frontier.sourceHash;
  if (!sourceHash) throw new Error(`no source hash for a ${kind} in contract ${contract}: the node does not know it`);
  return {
    contract, kind, agent, nonce: nonce(), body,
    agentPointers: frontier.agentPointers, contractPointers: kind === 'deploy' ? [] : frontier.contractPointers,
    sourceHash, selector: kind === 'call' ? (parsed.data ?? '').slice(0, 10).toLowerCase() : '',
    salts: { contract: salt(), method: salt(), data: salt() },
  };
}

/** A random nonce, as hex without 0x. */
export function nonce(): string {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return toHex(bytes).slice(2);
}

/** The time in unix seconds, for queries. */
export const now = (): number => Math.floor(Date.now() / 1000);

// Addresses.

/** An address in its checksummed form (EIP-55). */
export function checksum(address: string): Address {
  const lower = address.toLowerCase().replace(/^0x/, '');
  const hash = toHex(keccak256(utf8(lower))).slice(2);
  return '0x' + [...lower].map((c, i) => (parseInt(hash[i], 16) >= 8 ? c.toUpperCase() : c)).join('');
}

/**
 * The agent address of a public key (65 bytes, uncompressed): the last 20
 * bytes of the keccak256 of its coordinates, for P-256 and secp256k1 keys.
 */
export function addressOf(publicKey: Uint8Array): Address {
  if (publicKey.length !== 65 || publicKey[0] !== 4) throw new Error('a public key is 65 bytes, uncompressed');
  return checksum(toHex(keccak256(publicKey.slice(1)).slice(12)));
}

// EIP-712 digests, for the types above.

const STRUCTS: Record<string, readonly Field[]> = { ...TYPES, ...LAYERS };

/** A struct's EIP-712 type: its own, then the structs it uses, by name. */
function encodeType(name: string): string {
  const deps = new Set<string>();
  const visit = (n: string) => {
    for (const f of STRUCTS[n]) {
      if (f.type in LAYERS && !deps.has(f.type)) {
        deps.add(f.type);
        visit(f.type);
      }
    }
  };
  visit(name);
  const one = (n: string) => `${n}(${STRUCTS[n].map((f) => `${f.type} ${f.name}`).join(',')})`;
  return [one(name), ...[...deps].sort().map(one)].join('');
}

function encodeValue(type: Field['type'], value: unknown): Uint8Array {
  if (type in LAYERS) return hashStruct(type, value as Record<string, unknown>);
  switch (type) {
    case 'string': return keccak256(utf8(value as string));
    case 'bytes': return keccak256(fromHex((value as string) || '0x'));
    case 'address': return concat(new Uint8Array(12), fromHex(value as string));
    case 'uint64': {
      const out = new Uint8Array(32);
      let v = BigInt(value as number | string | bigint);
      for (let i = 31; v > 0n; i--, v >>= 8n) out[i] = Number(v & 0xffn);
      return out;
    }
    case 'bytes32': return fromHex(value as string);
    case 'bool': return encodeValue('uint64', value ? 1 : 0);
    case 'string[]': return keccak256(concat(...(value as string[]).map((v) => keccak256(utf8(v)))));
    case 'bytes32[]': return keccak256(concat(...((value ?? []) as string[]).map((v) => fromHex(v)))); // Go sends none as null
    default: throw new Error(`unsupported EIP-712 type ${type as string}`);
  }
}

function hashStruct(name: string, message: Record<string, unknown>): Uint8Array {
  return keccak256(concat(keccak256(utf8(encodeType(name))), ...STRUCTS[name].map((f) => encodeValue(f.type, message[f.name]))));
}

STRUCTS.EIP712Domain = [{ name: 'name', type: 'string' }, { name: 'version', type: 'string' }];
const domainSeparator = hashStruct('EIP712Domain', DOMAIN);

/** A transaction as its EIP-712 struct: its layers, each inside the one above. */
function layered(tx: Transaction): Record<string, unknown> {
  return {
    agent: tx.agent, kind: tx.kind, nonce: tx.nonce, agentPointers: tx.agentPointers, contractPointers: tx.contractPointers,
    contract: {
      salt: tx.salts.contract, sourceHash: tx.sourceHash, id: tx.contract,
      method: { salt: tx.salts.method, selector: tx.selector, data: { salt: tx.salts.data, body: tx.body } },
    },
  };
}

/** The EIP-712 digest of a message of one of TYPES. A transaction's is its id. */
export function digestOf<T extends MessageType>(type: T, message: Messages[T]): Uint8Array {
  const struct = type === 'Transaction' ? layered(message as Transaction) : message as unknown as Record<string, unknown>;
  return keccak256(concat(Uint8Array.of(0x19, 0x01), domainSeparator, hashStruct(type, struct)));
}

// Merkle trees: one signature over several messages signs the root of the
// tree of their digests, and each message travels with its proof. An inner
// node is keccak256(0x01 ‖ the smaller child ‖ the larger); a level with an
// odd number of nodes moves its last node up. The same as the node's
// (identity.MerkleTree).

function merkleParent(a: Uint8Array, b: Uint8Array): Uint8Array {
  return compare(a, b) > 0 ? keccak256(concat(Uint8Array.of(1), b, a)) : keccak256(concat(Uint8Array.of(1), a, b));
}

function compare(a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return a[i] - b[i];
  return 0;
}

/** The root of the tree that leaf and its proof are in. */
export function merkleRoot(leaf: Uint8Array, proof: Hex[]): Uint8Array {
  return proof.reduce((h, p) => merkleParent(h, fromHex(p)), leaf);
}

/** The root of the tree of leaves, in order, and each leaf's proof. */
export function merkleTree(leaves: Uint8Array[]): { root: Uint8Array; proofs: Hex[][] } {
  const proofs: Hex[][] = leaves.map(() => []);
  let level = leaves.map((leaf, i) => ({ hash: leaf, under: [i] }));
  while (level.length > 1) {
    const next: typeof level = [];
    for (let i = 0; i < level.length; i += 2) {
      const [a, b] = [level[i], level[i + 1]];
      if (!b) {
        next.push(a);
        break;
      }
      for (const leaf of a.under) proofs[leaf].push(toHex(b.hash));
      for (const leaf of b.under) proofs[leaf].push(toHex(a.hash));
      next.push({ hash: merkleParent(a.hash, b.hash), under: [...a.under, ...b.under] });
    }
    level = next;
  }
  return { root: level[0]?.hash ?? new Uint8Array(32), proofs };
}

// Signers.

/** A P-256 key made with WebCrypto (an app's key); the private key cannot be extracted. */
export async function newP256Key(): Promise<P256Key> {
  const pair = await crypto.subtle.generateKey({ name: 'ECDSA', namedCurve: 'P-256' }, false, ['sign', 'verify']);
  return { privateKey: pair.privateKey, publicKey: new Uint8Array(await crypto.subtle.exportKey('raw', pair.publicKey)) };
}

function envelope(scheme: Envelope['scheme'], publicKey: Uint8Array, sig: Uint8Array): Envelope {
  return { scheme, key: toHex(publicKey), sig: toHex(sig) };
}

/** A signer for a WebCrypto P-256 key: ECDSA with SHA-256 over the digest. */
export function p256Signer({ privateKey, publicKey }: P256Key): Signer {
  return {
    scheme: 'p256', publicKey,
    async signDigest(digest) {
      const sig = await crypto.subtle.sign({ name: 'ECDSA', hash: 'SHA-256' }, privateKey, buffer(digest));
      return envelope('p256', publicKey, new Uint8Array(sig));
    },
  };
}

/** A passkey: its credential id, and its public key (65 bytes, uncompressed). */
export interface Passkey {
  credentialId: Hex;
  publicKey: Uint8Array;
}

/**
 * Makes a passkey on this site (rpId: its domain). Returns its credential id
 * and public key. The phone, computer or security key asks the user.
 */
export async function createPasskey({ rpId = location.hostname, userName, displayName = userName }:
  { rpId?: string; userName: string; displayName?: string }): Promise<Passkey> {
  const userId = new Uint8Array(16);
  crypto.getRandomValues(userId);
  const challenge = new Uint8Array(32);
  crypto.getRandomValues(challenge);
  const cred = await navigator.credentials.create({
    publicKey: {
      challenge,
      rp: { id: rpId, name: 'ibc' },
      user: { id: userId, name: userName, displayName },
      pubKeyCredParams: [{ type: 'public-key', alg: -7 }], // ES256: P-256
      authenticatorSelection: { residentKey: 'required', userVerification: 'preferred' },
      attestation: 'none',
    },
  }) as PublicKeyCredential | null;
  if (!cred) throw new Error('no passkey was created');
  const response = cred.response as AuthenticatorAttestationResponse;
  if (response.getPublicKeyAlgorithm?.() !== -7) throw new Error('the passkey is not a P-256 key');
  const spki = response.getPublicKey();
  if (!spki) throw new Error('the passkey has no public key');
  const key = await crypto.subtle.importKey('spki', spki, { name: 'ECDSA', namedCurve: 'P-256' }, true, ['verify']);
  return {
    credentialId: toHex(new Uint8Array(cred.rawId)),
    publicKey: new Uint8Array(await crypto.subtle.exportKey('raw', key)),
  };
}

/** Asks the user to choose one of this site's passkeys; returns its credential id. */
export async function choosePasskey({ rpId = location.hostname }: { rpId?: string } = {}): Promise<Hex> {
  const challenge = new Uint8Array(32);
  crypto.getRandomValues(challenge);
  const cred = await navigator.credentials.get({ publicKey: { challenge, rpId, userVerification: 'preferred' } }) as
    PublicKeyCredential | null;
  if (!cred) throw new Error('no passkey was chosen');
  return toHex(new Uint8Array(cred.rawId));
}

/** A signer for a passkey: the digest is the WebAuthn challenge. */
export function passkeySigner({ credentialId, publicKey, rpId = location.hostname }: Passkey & { rpId?: string }): Signer {
  return {
    scheme: 'webauthn', publicKey,
    async signDigest(digest) {
      const cred = await navigator.credentials.get({
        publicKey: {
          challenge: buffer(digest), rpId, userVerification: 'preferred',
          allowCredentials: [{ type: 'public-key', id: buffer(fromHex(credentialId)) }],
        },
      }) as PublicKeyCredential | null;
      if (!cred) throw new Error('the passkey did not sign');
      const r = cred.response as AuthenticatorAssertionResponse;
      return {
        ...envelope('webauthn', publicKey, new Uint8Array(r.signature)),
        authenticatorData: toHex(new Uint8Array(r.authenticatorData)),
        clientDataJSON: new TextDecoder().decode(r.clientDataJSON),
      };
    },
  };
}

/** Signs a message of one of TYPES. Returns its digest and envelope. */
export async function sign<T extends MessageType>(signer: Signer, type: T, message: Messages[T], label?: string):
  Promise<{ digest: Uint8Array; envelope: Envelope }> {
  const digest = digestOf(type, message);
  return { digest, envelope: await signer.signDigest(digest, { type, message, ...(label ? { label } : {}) } as Item) };
}

/**
 * Signs several messages with one signature, over the root of their Merkle
 * tree: one envelope for each, in order, with its proof. With a passkey, the
 * user approves once.
 */
export async function signBatch(signer: Signer, items: Item[]): Promise<Envelope[]> {
  const { root, proofs } = merkleTree(items.map(({ type, message }) => digestOf(type, message as never)));
  const env = await signer.signDigest(root, items.length === 1 ? items[0] : { type: 'Batch', messages: items });
  return proofs.map((proof) => (proof.length ? { ...env, proof } : env));
}

/**
 * The grants a consent needs for the agent's node: one for each function it
 * names, one for deploys and one for joins if it allows them.
 */
export function grantsOf(consent: Consent, nodeKey: Address): Grant[] {
  const grant = (kind: Grant['kind'], fn = ''): Grant => (
    { agent: consent.agent, nodeKey, sourceHash: consent.sourceHash, kind, function: fn, nonce: nonce() });
  return [
    ...consent.functions.map((f) => grant('call', f)),
    ...(consent.deploy ? [grant('deploy')] : []),
    ...(consent.join ? [grant('join')] : []),
    ...(consent.leave ? [grant('leave')] : []),
  ];
}
