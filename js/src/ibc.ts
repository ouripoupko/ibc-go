// The ibc client, for browsers and Node.js 20+.
//
// An agent has two keys (see docs/keys.md): its root key, on the user's
// device, which signs everything the user approves; and its node's key,
// which signs transactions silently, only those the user allowed, under the
// user's grants. Apps get a key of their own, which the node knows from the
// user's consent: with it they read, and ask the node for silent calls,
// deploys and joins.
//
// Two clients:
//   - Ibc: talks to the node with the agent's keys: the root signs
//     transactions; an app key (or the root) signs queries. The node's own
//     web page uses it, and so can tools.
//   - IbcApp: for an app on another site. It reads and writes silently where
//     the user allowed it, and otherwise opens the user's node, where the user
//     approves with the root passkey.

import {
  type Address, type Envelope, type Hex, type P256Key, type Signer, type Transaction, type Query, type Registration,
  type Consent, type Grant, type Device, type Publish, type Sources, type Frontier,
  newP256Key, newTransaction, nonce, now, p256Signer, sign, sourceHashOf, toHex,
} from './keys.js';

/**
 * The version of the node's API that this client speaks: its HTTP calls and
 * its approval page's messages. A node answers node_info, and its approval
 * page says it is ready, with its apiVersion and its minApiVersion: it serves
 * clients of any version from minApiVersion to apiVersion. The client refuses
 * a node that does not serve its version.
 */
export const API_VERSION = 3;

/**
 * The oldest API version that a node built with this client still serves
 * (its approval page uses it). Raise it only when the API changes so that
 * older clients would break; an addition leaves it alone.
 */
export const MIN_API_VERSION = 3;

/** Whether a node of apiVersion, serving clients from minApiVersion on, serves this client. */
export function servesClient(apiVersion?: unknown, minApiVersion?: unknown): boolean {
  if (typeof apiVersion !== 'number' || !Number.isInteger(apiVersion)) return false;
  const min = typeof minApiVersion === 'number' && Number.isInteger(minApiVersion) ? minApiVersion : apiVersion;
  return min <= API_VERSION && API_VERSION <= apiVersion;
}

function versionError(node: string, apiVersion?: unknown, minApiVersion?: unknown): IbcError {
  const max = typeof apiVersion === 'number' ? apiVersion : 0;
  const min = typeof minApiVersion === 'number' ? minApiVersion : max;
  const speaks = min === max ? `API version ${max}` : `API versions ${min} to ${max}`;
  return new IbcError(`the node at ${node} speaks ${speaks}; this client speaks ${API_VERSION}`);
}

export class IbcError extends Error {
  override name = 'IbcError';
}

/**
 * A read's value: the node answers a read the contract failed (a revert, a
 * wrong argument, an unknown function) with { error }, which this throws.
 */
function readValue(reply: unknown): unknown {
  if (reply && typeof reply === 'object' && !Array.isArray(reply)) {
    const keys = Object.keys(reply);
    if (keys.length === 1 && keys[0] === 'error') throw new IbcError(String((reply as { error: unknown }).error));
  }
  return reply;
}

/** Does an error mean the user must approve on the node's page? */
export const needsApproval = (err: unknown): boolean =>
  /needs your approval|nor an app it connected/.test((err as Error | undefined)?.message ?? '');

/** An event of the agent's stream: the outcome of a request. */
export interface IbcEvent {
  /** The id of the request this event answers. */
  request: string;
  /** The contract, or null for an agent's registration. */
  contract: string | null;
  action: string;
  /** The outcome: a function's result, true or false, or an error string. */
  reply: unknown;
  /** For a call: its function's selector, and its revert data if it reverted (hex). */
  selector?: Hex;
  revert?: Hex;
  /**
   * Set, to the same text as reply, when the transaction failed: a revert, an
   * argument the function does not take, an unknown function. (A function
   * may return a string, so reply alone does not tell.)
   */
  error?: string;
  state_root?: Hex;
  agent?: Address;
  /**
   * For join_contract, on the joiner's node: its check of the contract's
   * source against the deployed code ('verified', 'unchecked' or
   * 'mismatch'), and why it could not check, or why it did not join.
   */
  source_check?: SourceCheck;
  reason?: string;
  /** For join_contract: the source hash the join named. */
  source_hash?: Hex;
  /** The events the contract emitted, if the transaction succeeded. */
  logs?: Log[];
}

/**
 * An event a contract emitted. The node decodes it with the source's ABIs
 * when the source declares it: event, signature and args are then set. An
 * indexed string, bytes, array or struct argument is its hash.
 */
export interface Log {
  /** The contract of the agreement that emitted it. */
  address: Address;
  topics: Hex[];
  data: Hex;
  event?: string;
  signature?: string;
  /** By argument name (or position, for an unnamed one); integers as decimal strings. */
  args?: Record<string, unknown>;
}

/** A log with the transaction that emitted it, as logs() returns it. */
export interface LogEntry extends Log {
  /** The transaction's position in the contract's ledger. */
  index: number;
  /** The log's position among the transaction's logs, from 0. */
  position: number;
  /** The transaction's id, the agent that sent it, and its consensus time (YYYYMMDDHHMMSSffffff, UTC). */
  tx: Hex;
  agent: Address;
  timestamp: string;
}

/** Which logs to return, as Ethereum's eth_getLogs selects them. */
export interface LogFilter {
  /** The first ledger index (default: from the start). */
  from?: number;
  /** About how many logs (default 100, at most 1000); a transaction's logs are never split. */
  limit?: number;
  /** An event of the source, by name or signature: its logs only. */
  event?: string;
  /** A contract of the agreement, or several. */
  address?: Address | Address[];
  /** By position: null (any), a topic, or several (any of them). Use topic() for an address or a number. */
  topics?: (Hex | Hex[] | null)[];
}

/** One page of logs. */
export interface LogPage {
  logs: LogEntry[];
  /** Ask from here for the next page, or, when more is false, for later logs. */
  next: number;
  more: boolean;
  /** The first index whose logs the node kept: it does not know the logs of earlier transactions. */
  logs_from: number;
}

/** An indexed address or unsigned integer as a topic, for a LogFilter. */
export function topic(value: Address | bigint | number): Hex {
  const hex = typeof value === 'string' ? value.replace(/^0x/i, '') : BigInt(value).toString(16);
  if (hex.length > 64 || !/^[0-9a-fA-F]*$/.test(hex)) throw new IbcError(`${value} is not an address or a uint256`);
  return `0x${hex.toLowerCase().padStart(64, '0')}`;
}

/**
 * A node's check of a contract's source, when its agent joined: the source
 * compiles to the deployed code ('verified'); the node could not compile it
 * ('unchecked', with the reason); or it does not, and the node did not join
 * ('mismatch').
 */
export type SourceCheck = 'verified' | 'unchecked' | 'mismatch';

/**
 * The state of the event stream:
 *   - connecting: opening it;
 *   - open: events arrive;
 *   - reconnecting: it broke (the network, the node restarting), and the
 *     client opens it again, after a delay that grows to 30 seconds;
 *   - closed: not open, and not reconnecting: before connect(), after close(),
 *     after the node refused it, or when reopening would need the user's
 *     passkey (call connect() again, from a click).
 * Events sent while the stream was not open are lost: after reconnecting,
 * read again what the app shows.
 */
export type StreamStatus = 'connecting' | 'open' | 'reconnecting' | 'closed';

/** The node refused the stream (a bad query, or an app the user has not approved): reconnecting would not help. */
class StreamRefused extends IbcError {}

/** A contract, as the node lists it. */
export interface ContractSummary {
  id: string;
  name?: string;
  contract?: string;
  protocol?: string;
  pid?: Address;
  address?: string;
  code?: Hex;
  /** The ABIs of the source's contracts, by name ("path:Name"); contract names the root one. */
  abis?: ABIs;
  /** The membership functions the root contract defines (approve_partner, ...). */
  membership?: string[];
  /** The contract's Solidity source: its files, by path. */
  source?: Sources;
  compiler?: unknown;
  role: 'partner' | 'guest';
  /** Whether the agent lets anyone read its copy (public_read). */
  public?: boolean;
  hosts?: { agent: Address; nodeKey: Address; node: string }[];
  evm_address?: Address;
  state_root?: Hex;
  block_number?: number;
  deploy_error?: string;
  /** For a contract the agent joined: the node's check of its source (see SourceCheck). */
  source_check?: SourceCheck;
  source_check_reason?: string;
  [field: string]: unknown;
}

/** An app the agent connected, as the node keeps it. */
export interface AppRecord {
  agent: Address;
  app: string;
  keys: Hex[];
  /** What the app may do without asking, by contract source hash (sourceHashOf). */
  permissions: Record<Hex, {
    read: boolean; public: boolean; deploy: boolean; join: boolean; leave: boolean; functions: string[];
    /** The root's grants for the node, by what each lets it sign: a function's signature, "deploy" or "join". */
    grants?: Record<string, unknown>;
  }>;
}

/** One function, constructor, event or error of an ABI. */
export interface AbiItem {
  type: string;
  name?: string;
  inputs?: AbiParam[];
  outputs?: AbiParam[];
  stateMutability?: string;
  [field: string]: unknown;
}

export interface AbiParam {
  name: string;
  type: string;
  components?: AbiParam[];
  [field: string]: unknown;
}

/** The ABIs of a source's contracts, by name ("path:Name"). */
export type ABIs = Record<string, AbiItem[]>;

/** What the node compiled: the deploy needs it. */
export interface Compiled {
  /** The contract to deploy, by its name in the source: "path:Name". */
  contract: string;
  code: Hex;
  /** Its ABI. */
  abi: AbiItem[];
  /** The ABIs of all the source's contracts, and the membership functions the contract defines. */
  abis: ABIs;
  membership: string[];
  /** sourceHashOf(the source). */
  sourceHash: Hex;
  compiler: { version: string; settings: unknown };
}

/** A parameter's canonical type, as signatures write it: tuples as (types). */
function canonicalType(p: AbiParam): string {
  return p.type.startsWith('tuple') ? `(${(p.components ?? []).map(canonicalType).join(',')})${p.type.slice(5)}` : p.type;
}

/** A call in words, for a page to show while it is signed: "increment 5". */
export function describe(what: string, values: object = {}): string {
  return [what, ...Object.values(values).map((v) => (typeof v === 'string' ? v : JSON.stringify(v)))].join(' ');
}

/** A function's signature, as grants and consents name it: "pay(address,uint256)". */
export function signatureOf(item: AbiItem): string {
  return `${item.name}(${(item.inputs ?? []).map(canonicalType).join(',')})`;
}

/** Whether a function only reads (view or pure). */
export const isReadFunction = (item: AbiItem): boolean => item.stateMutability === 'view' || item.stateMutability === 'pure';

/** A function of a source, and the contracts that have it. */
export interface SourceFunction {
  item: AbiItem;
  signature: string;
  contracts: string[];
}

/** The functions of a source, by signature: each once, with the contracts that have it. */
export function functionsOf(abis: ABIs): SourceFunction[] {
  const bySig = new Map<string, SourceFunction>();
  for (const [name, abi] of Object.entries(abis ?? {}).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
    for (const item of abi ?? []) {
      if (item.type !== 'function') continue;
      const signature = signatureOf(item);
      const f = bySig.get(signature);
      if (f) f.contracts.push(name);
      else bySig.set(signature, { item, signature, contracts: [name] });
    }
  }
  return [...bySig.values()];
}

/**
 * A function of a source by its signature ("pay(address,uint256)"), or by
 * its name if only one function of the source has that name.
 */
export function functionOf(abis: ABIs, nameOrSignature: string): SourceFunction {
  const all = functionsOf(abis);
  const found = nameOrSignature.includes('(')
    ? all.filter((f) => f.signature === nameOrSignature)
    : all.filter((f) => f.item.name === nameOrSignature);
  if (found.length === 1) return found[0];
  if (found.length === 0) throw new IbcError(`unknown method "${nameOrSignature}"`);
  throw new IbcError(`the source has several functions named ${nameOrSignature} (${found.map((f) => f.signature).join(', ')}): name it by its signature`);
}

/** Where a call goes: at, a contract in the agreement's world; default, the root contract. */
export interface CallOptions {
  at?: Address;
}

/**
 * The constructor's arguments, by name. (Typed as object: every object
 * inherits a `constructor`, so only an own property counts; see ctorOf.)
 */
export type ConstructorArgs = object;

/** The constructor's arguments given in o: its own `constructor` property, or none. */
function ctorOf(o: object): Record<string, unknown> {
  return Object.hasOwn(o, 'constructor') ? (o as { constructor: Record<string, unknown> }).constructor : {};
}

/**
 * A contract to deploy: what the node compiled (compile()), with its source.
 * Joiners compile the source again with the same compiler, and compare.
 */
export interface DeployInput {
  name: string;
  /** What compile() made of the source: the root contract, its code, the ABIs and membership functions. */
  contract: string;
  code: Hex;
  abis: ABIs;
  membership: string[];
  /** The constructor's arguments, by name (the node encodes them); or args, already encoded. */
  constructor?: ConstructorArgs;
  args?: Hex;
  protocol?: string;
  /** The rules the contract runs by; unset: the newest the node runs. */
  protocolVersion?: number;
  source: Sources;
  compiler: unknown;
  [field: string]: unknown;
}

/** A transaction and the root's signature. */
export interface SignedTx {
  tx: Transaction;
  signature: Envelope;
}

/** A query and its signature. */
export interface SignedQuery {
  query: Query;
  signature: Envelope;
}

interface RequestOptions {
  agent?: string;
  contract?: string;
  method?: string;
  body?: unknown;
  auth?: SignedQuery;
}

export interface IbcKeys {
  /** The agent id. */
  agent: Address;
  /** A signer for the root key (see keys.ts). */
  root?: Signer;
  /** A WebCrypto key the node knows from the user's consent, which signs queries without asking. */
  appKey?: P256Key;
}

export class Ibc {
  readonly url: string;
  readonly agent: Address;
  root?: Signer;
  appKey?: P256Key;
  /** The node's key, which the agent's registration authorizes. */
  nodeKey: Address = '';
  /**
   * The newest protocol version the node runs (0: a node from before
   * versions). A deploy names it: the contract runs by those rules.
   */
  protocolVersion = 0;
  #pending = new Map<string, { resolve: (event: IbcEvent) => void; timer: ReturnType<typeof setTimeout> }>();
  #inFlight = new Set<IbcEvent[]>(); // per request being sent: the events that arrive meanwhile
  #listeners = new Set<(event: IbcEvent) => void>();
  // The event stream.
  #status: StreamStatus = 'closed';
  #statusListeners = new Set<(status: StreamStatus, error?: Error) => void>();
  #running = false; // the stream should be open: reconnect when it breaks
  #controller: AbortController | null = null; // the open attempt or connection
  #wake: (() => void) | null = null; // ends the wait before the next attempt
  #ready: { promise: Promise<void>; resolve: () => void; reject: (err: Error) => void } | null = null;

  /**
   * How long the stream may stay silent before the client takes it for broken
   * and reconnects. The node sends a keep-alive every 10 seconds.
   */
  streamTimeoutMs = 30000;
  /** The first delay before reconnecting; it doubles with each failure, up to 30 seconds. */
  reconnectDelayMs = 1000;

  /**
   * Connects to a node as an agent.
   * @param url the node, e.g. 'https://node.example'
   */
  static async connect(url: string, { agent, root, appKey }: IbcKeys): Promise<Ibc> {
    const ibc = new Ibc(url, agent);
    ibc.root = root;
    ibc.appKey = appKey;
    const info = await ibc.request('GET', 'node_info', { agent: '' }) as
      { nodeKey: Address; apiVersion?: number; minApiVersion?: number; protocolVersion?: number };
    if (!servesClient(info.apiVersion, info.minApiVersion)) throw versionError(ibc.url, info.apiVersion, info.minApiVersion);
    ibc.nodeKey = info.nodeKey;
    if (Number.isInteger(info.protocolVersion) && info.protocolVersion! > 0) ibc.protocolVersion = info.protocolVersion!;
    return ibc;
  }

  /** What a node knows of a registered agent: { agent, rootKey, rootScheme, credential }. */
  static async agentInfo(url: string, { agent = '', credential = '' }: { agent?: string; credential?: string }):
    Promise<{ agent: Address; rootKey: Hex; rootScheme: string; credential: Hex }> {
    const base = url.replace(/\/+$/, '');
    const path = agent ? `/${agent}` : '';
    const res = await fetch(`${base}/ibc/app${path}?action=agent_info${credential ? `&credential=${credential}` : ''}`);
    const reply = await res.json();
    if (reply?.message) throw new IbcError(reply.message);
    return reply;
  }

  /**
   * An anonymous read of a public contract: a view or pure function of the
   * agent's copy, if the agent lets anyone read it. No key and no signature;
   * the function runs with msg.sender the zero address.
   */
  static async publicRead(url: string, agent: Address, contract: string, method: string,
    values: Record<string, unknown> = {}, { at }: CallOptions = {}): Promise<unknown> {
    const base = url.replace(/\/+$/, '');
    const path = [agent, contract, method].map(encodeURIComponent).join('/');
    const to = at ? `&to=${encodeURIComponent(at)}` : '';
    const res = await fetch(`${base}/ibc/app/${path}?action=public_read&values=${encodeURIComponent(JSON.stringify(values))}${to}`);
    const reply = await res.json();
    if (reply && typeof reply === 'object' && !Array.isArray(reply) && 'message' in reply) {
      throw new IbcError(String(reply.message));
    }
    return readValue(reply);
  }

  constructor(url: string, agent: Address) {
    this.url = url.replace(/\/+$/, '');
    this.agent = agent;
  }

  /** One request to /ibc/app. Returns the decoded JSON reply. auth is a signed query for the URL. */
  async request(verb: string, action: string, { agent = this.agent, contract = '', method = '', body, auth }: RequestOptions = {}):
    Promise<any> {
    const path = [agent, contract, method].filter(Boolean).map(encodeURIComponent).join('/');
    const query = `action=${action}` + (auth ? `&auth=${encodeURIComponent(JSON.stringify(auth))}` : '');
    const res = await fetch(`${this.url}/ibc/app${path ? '/' + path : ''}?${query}`, {
      method: verb,
      headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const reply = await res.json();
    if (reply && typeof reply === 'object' && !Array.isArray(reply) && 'message' in reply) {
      throw new IbcError(String(reply.message));
    }
    return reply;
  }

  /**
   * Signs a transaction with the root key: body is an object, sent as JSON
   * text; label says what it does, for the page to show while signing. The
   * pointers and the source hash come from the node (frontier).
   */
  async sign(kind: string, contract: string, body: unknown, label?: string): Promise<SignedTx> {
    if (!this.root) throw new IbcError('no root key to sign with');
    const tx: Transaction = newTransaction({ contract, kind, agent: this.agent, body: JSON.stringify(body) },
      await this.frontier(kind === 'deploy' ? '' : contract));
    const { envelope } = await sign(this.root, 'Transaction', tx, label);
    return { tx, signature: envelope };
  }

  /**
   * What goes in the agent's next transaction in contract (none: a deploy):
   * the pointers of the DAG of the agent's transactions, and the contract's
   * source hash. Only the agent may ask: apps never sign transactions.
   */
  async frontier(contract = ''): Promise<Frontier> {
    return this.request('GET', 'get_frontier', { contract, auth: await this.query('get_frontier', { contract }) });
  }

  /**
   * Signs a query to the node, with the app key (silently) or else the root.
   * A query is accepted once, within a minute of signing.
   */
  async query(action: string, { contract = '', body, signer }: { contract?: string; body?: unknown; signer?: Signer } = {}):
    Promise<SignedQuery> {
    const query: Query = {
      agent: this.agent, action, target: this.agent, contract,
      body: body === undefined ? '' : JSON.stringify(body),
      time: now(), nonce: nonce(),
    };
    const s = signer ?? (this.appKey ? p256Signer(this.appKey) : this.root);
    if (!s) throw new IbcError('no key to sign a query with');
    const { envelope } = await sign(s, 'Query', query);
    return { query, signature: envelope };
  }

  /** The event stream's state. */
  get streamStatus(): StreamStatus {
    return this.#status;
  }

  /**
   * Calls fn(status, error) whenever the event stream's state changes; error
   * says why it is reconnecting or closed. Returns a function that stops it.
   */
  onStatus(fn: (status: StreamStatus, error?: Error) => void): () => void {
    this.#statusListeners.add(fn);
    return () => { this.#statusListeners.delete(fn); };
  }

  #setStatus(status: StreamStatus, error?: Error): void {
    if (status === this.#status && !error) return;
    this.#status = status;
    for (const fn of this.#statusListeners) fn(status, error);
  }

  /**
   * Opens the event stream, and keeps it open: if it breaks, the client opens
   * it again (see StreamStatus). Resolves once it is open; rejects if the node
   * refuses it, or if close() is called first. While the network is down, it
   * waits.
   */
  connect(): Promise<void> {
    if (this.#status === 'open') return Promise.resolve();
    if (!this.#ready) {
      let resolve!: () => void;
      let reject!: (err: Error) => void;
      const promise = new Promise<void>((res, rej) => { resolve = res; reject = rej; });
      promise.catch(() => {}); // a caller may not wait for it
      this.#ready = { promise, resolve, reject };
    }
    const { promise } = this.#ready;
    if (!this.#running) void this.#run();
    return promise;
  }

  /** Whether the stream can be opened again without asking the user (a passkey asks). */
  #silent(): boolean {
    return Boolean(this.appKey) || (this.root !== undefined && this.root.scheme !== 'webauthn');
  }

  /** Keeps the stream open until close(), or until it cannot be. */
  async #run(): Promise<void> {
    this.#running = true;
    this.#setStatus('connecting');
    let failures = 0;
    while (this.#running) {
      let error: Error;
      try {
        await this.#open(() => {
          failures = 0;
          this.#setStatus('open');
          this.#ready?.resolve();
          this.#ready = null;
        });
        error = new IbcError('the node closed the event stream');
      } catch (err) {
        error = err as Error;
      }
      if (!this.#running) return;
      if (error instanceof StreamRefused) {
        this.#stop(error);
        return;
      }
      if (!this.#silent()) {
        this.#stop(new IbcError(`the event stream closed (${error.message}); call connect() to open it again`));
        return;
      }
      this.#setStatus('reconnecting', error);
      const delay = Math.min(this.reconnectDelayMs * 2 ** failures, 30000);
      failures++;
      await new Promise<void>((resolve) => {
        const timer = setTimeout(resolve, delay);
        this.#wake = () => { clearTimeout(timer); resolve(); };
      });
      this.#wake = null;
    }
  }

  /** Ends the stream for good: the waiters of connect() are told why. */
  #stop(error: Error): void {
    this.#running = false;
    this.#setStatus('closed', error);
    this.#ready?.reject(error);
    this.#ready = null;
  }

  /** Opens the stream once and reads it until it ends; calls opened() when the node has subscribed us. */
  async #open(opened: () => void): Promise<void> {
    const controller = new AbortController();
    this.#controller = controller;
    let silentTimer: ReturnType<typeof setTimeout> | undefined;
    const quiet = () => {
      clearTimeout(silentTimer);
      silentTimer = setTimeout(() => controller.abort(new IbcError('the event stream went silent')), this.streamTimeoutMs);
    };
    try {
      const auth = await this.query('stream');
      quiet();
      const res = await fetch(`${this.url}/stream?auth=${encodeURIComponent(JSON.stringify(auth))}`, { signal: controller.signal });
      if (!res.ok || !res.body) {
        const message = await res.json().then((r) => r?.message, () => res.statusText);
        const err = `event stream: ${message || res.status}`;
        // 4xx: the node refuses this query; anything else may pass.
        throw res.status >= 400 && res.status < 500 ? new StreamRefused(err) : new IbcError(err);
      }
      const reader = res.body.getReader();
      const decoder = new TextDecoder();
      let buffer = '';
      let connected = false;
      for (;;) {
        const { value, done } = await reader.read();
        if (done) return; // the node closed it
        quiet();
        buffer += decoder.decode(value, { stream: true });
        let end;
        while ((end = buffer.indexOf('\n\n')) >= 0) {
          const chunk = buffer.slice(0, end);
          buffer = buffer.slice(end + 2);
          if (!connected) {
            connected = true;
            opened();
          }
          const data = chunk.startsWith('data: ') ? chunk.slice(6) : '';
          if (data) this.#dispatch(JSON.parse(data) as IbcEvent);
        }
      }
    } catch (err) {
      // An abort's reason says why: silence, or close().
      throw controller.signal.aborted && controller.signal.reason instanceof Error ? controller.signal.reason : err;
    } finally {
      clearTimeout(silentTimer);
      if (this.#controller === controller) this.#controller = null;
    }
  }

  #dispatch(event: IbcEvent): void {
    for (const listener of this.#listeners) listener(event);
    const waiter = this.#pending.get(event.request);
    if (waiter) {
      this.#pending.delete(event.request);
      clearTimeout(waiter.timer);
      waiter.resolve(event);
    } else {
      for (const seen of this.#inFlight) seen.push(event);
    }
  }

  /** Calls fn(event) for every event on the stream. Returns a function that stops it. */
  onEvent(fn: (event: IbcEvent) => void): () => void {
    this.#listeners.add(fn);
    return () => { this.#listeners.delete(fn); };
  }

  /** Sends a request whose result arrives on the event stream, and waits for that event. */
  async submit(verb: string, action: string, options: RequestOptions, timeoutMs = 60000): Promise<IbcEvent> {
    await this.connect();
    // The request's id comes back in the reply, but its outcome can arrive on
    // the stream before the reply does: collect events while the request is
    // in flight, and look for the outcome among them.
    const seen: IbcEvent[] = [];
    this.#inFlight.add(seen);
    let id: string | null;
    try {
      id = await this.request(verb, action, options);
    } finally {
      this.#inFlight.delete(seen);
    }
    if (id === null) throw new IbcError(`${action}: nothing to do`);
    const early = seen.find((event) => event.request === id);
    if (early) return early;
    const want = id;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.#pending.delete(want);
        reject(new IbcError(`no result for request ${want}`));
      }, timeoutMs);
      this.#pending.set(want, { resolve, timer });
    });
  }

  /**
   * The registration of this agent on the node: it authorizes the node's key
   * to act for the agent. credential is the root passkey's id, if the root is one.
   */
  registration(credential: Hex = '0x'): Registration {
    return { agent: this.agent, node: this.url, nodeKey: this.nodeKey, credential, nonce: nonce() };
  }

  /** Registers this agent. signature: the root's envelope, if signed already (in a batch). */
  async register(registration: Registration = this.registration(), signature: Envelope | null = null): Promise<unknown> {
    if (!signature) {
      if (!this.root) throw new IbcError('no root key to sign with');
      ({ envelope: signature } = await sign(this.root, 'Registration', registration));
    }
    const event = await this.submit('PUT', 'register_agent', { body: { registration, signature } });
    return event.reply;
  }

  /** Is this agent registered on the node? */
  exists(): Promise<boolean> {
    return this.request('GET', 'is_exist_agent');
  }

  /**
   * Compiles Solidity source on the node: its files, by path, which import
   * each other by those paths (nothing else is fetched). contract names the
   * contract to deploy, "Name" or "path:Name"; it may be left out if the
   * source has only one deployable contract.
   */
  compile(source: Sources, contract = ''): Promise<Compiled> {
    return this.request('POST', 'compile', { agent: '', body: { source, contract } });
  }

  /**
   * ABI-encodes values for one ABI item, on the node: a function's calldata,
   * or a constructor's arguments.
   */
  async encode(item: AbiItem, values: Record<string, unknown> = {}): Promise<Hex> {
    return (await this.request('POST', 'encode', { agent: '', body: { abi: item, values } })).data;
  }

  #abis = new Map<string, ABIs>(); // contract id -> the ABIs its deploy carries

  /** The ABIs of a contract's source, as its deploy carries them. */
  async abis(contract: string): Promise<ABIs> {
    let abis = this.#abis.get(contract);
    if (!abis) {
      abis = (await this.contract(contract)).abis;
      if (!abis) throw new IbcError(`no contract ${contract} here`);
      this.#abis.set(contract, abis);
    }
    return abis;
  }

  /** The calldata of a call of method (a name or a signature) of a contract's source. */
  async calldata(contract: string, method: string, values: Record<string, unknown> = {}): Promise<Hex> {
    return this.encode(functionOf(await this.abis(contract), method).item, values);
  }

  /** The deploy transaction's body, for a compiled contract; the node encodes the constructor's arguments. */
  async deployBody(input: DeployInput): Promise<Record<string, unknown>> {
    const { name, contract, code, abis, membership, source, compiler, ...rest } = input;
    delete rest.constructor;
    let args = rest.args;
    if (args === undefined) {
      const ctor = (abis[contract] ?? []).find((x) => x.type === 'constructor');
      args = ctor ? await this.encode(ctor, ctorOf(input)) : '0x';
    }
    const protocolVersion = rest.protocolVersion ?? (this.protocolVersion || undefined);
    return {
      name, default_app: '', profile: '', ...rest, ...(protocolVersion ? { protocolVersion } : {}),
      contract, code: code.trim(), args, abis, membership, node: this.url, nodeKey: this.nodeKey, source, compiler,
    };
  }

  /**
   * Deploys a contract and returns its id once it is live. tx: the deploy
   * transaction, if signed already (in a batch); otherwise the root signs it.
   */
  async deploy(contract: DeployInput | null, tx: SignedTx | null = null): Promise<string> {
    if (!tx && !contract) throw new IbcError('nothing to deploy');
    const body = tx ?? await this.sign('deploy', '', await this.deployBody(contract!), describe(`deploy ${contract!.name}`, ctorOf(contract!)));
    const event = await this.submit('PUT', 'deploy_contract', { body });
    if (event.reply !== true) throw new IbcError(`deploy failed: ${String(event.reply)}`);
    return event.contract!;
  }

  /**
   * A transaction signed by the root key: changes the agreement's state.
   * method is a function of the contract's source, by name or signature; it
   * runs on the root contract, or on the contract at `at`. Resolves with the
   * function's return value; rejects with the revert reason.
   */
  async write(contract: string, method: string, values: Record<string, unknown> = {}, { at }: CallOptions = {}): Promise<unknown> {
    const { item } = functionOf(await this.abis(contract), method);
    const data = await this.encode(item, values);
    return this.#result(await this.submit('POST', 'contract_write',
      { contract, body: await this.sign('call', contract, at ? { to: at, data } : { data }, describe(item.name ?? method, values)) }));
  }

  /**
   * A deploy the node signs silently, if the user lets this app deploy this
   * source: the node compiles it, and encodes the constructor's arguments.
   * Resolves with the contract's id once it is live. public: makes the
   * user's copy public once live, if the user lets this app (otherwise it
   * needs the user); unset, private.
   */
  async deploySilently(input: {
    source: Sources; contract?: string; name?: string; constructor?: ConstructorArgs; protocol?: string; public?: boolean;
  }): Promise<string> {
    const { source, contract = '', name = '', protocol = '' } = input;
    const body = await this.query('deploy_contract', {
      body: { source, contract, name, constructor: ctorOf(input), protocol, ...(typeof input.public === 'boolean' ? { public: input.public } : {}) },
    });
    const event = await this.submit('PUT', 'deploy_contract', { body });
    if (event.reply !== true) throw new IbcError(`deploy failed: ${String(event.reply)}`);
    return event.contract!;
  }

  /**
   * A join the node signs silently, if the user lets this app join contracts
   * of this source: sourceHash is the hash of the source the app expects the
   * contract to be of (sourceHashOf); the members refuse the join if it is
   * another. Resolves with the join's id; the outcome arrives later, as a
   * join_contract event for it (onEvent). null: the agent has the contract.
   * public: as for deploySilently.
   */
  async joinSilently(contract: string, memberUrl: string, memberAgent: Address,
    { sourceHash, guest = false, profile = '', public: isPublic }: { sourceHash: Hex; guest?: boolean; profile?: string; public?: boolean }):
    Promise<string | null> {
    const body = await this.query('join_contract', {
      contract,
      body: { sourceHash, partner: { address: memberUrl, agent: memberAgent }, guest, profile, ...(typeof isPublic === 'boolean' ? { public: isPublic } : {}) },
    });
    await this.connect(); // so the outcome is heard
    return this.request('PUT', 'join_contract', { contract, body });
  }

  /**
   * A leave the node signs silently, if the user lets this app leave
   * contracts of this source. Resolves with the decision.
   */
  async leaveSilently(contract: string): Promise<unknown> {
    const body = await this.query('leave_contract', { contract, body: {} });
    return this.#result(await this.submit('PUT', 'leave_contract', { contract, body }));
  }

  /**
   * Makes the agent's copy of a contract public, or private again, if the
   * user lets this app do it for this source. Resolves with the new setting.
   */
  async setPublicSilently(contract: string, isPublic: boolean): Promise<boolean> {
    const body = await this.query('set_public', { contract, body: { public: isPublic } });
    return this.request('PUT', 'set_public', { contract, body });
  }

  /** A call the node signs silently, if the user allowed this app this function. */
  async writeSilently(contract: string, method: string, values: Record<string, unknown> = {}, { at }: CallOptions = {}): Promise<unknown> {
    const body = await this.query('contract_write', { contract, body: { method, values, ...(at ? { to: at } : {}) } });
    return this.#result(await this.submit('POST', 'contract_write', { contract, body }));
  }

  #result(event: IbcEvent): unknown {
    if (event.error) throw new IbcError(event.error);
    return event.reply;
  }

  /**
   * A read of a view or pure function, on the root contract or on the
   * contract at `at`: returns its result, at once.
   */
  async read(contract: string, method: string, values: Record<string, unknown> = {},
    { at, signer }: CallOptions & { signer?: Signer } = {}): Promise<unknown> {
    const body = await this.query('contract_read', { contract, body: { method, values, ...(at ? { to: at } : {}) }, signer });
    return readValue(await this.request('POST', 'contract_read', { contract, body }));
  }

  /**
   * The events a contract emitted, oldest first: one page of those that
   * pass the filter. To follow new ones, ask again from page.next, or listen
   * to the event stream.
   */
  async logs(contract: string, filter: LogFilter = {}): Promise<LogPage> {
    const body = await this.query('get_logs', { contract, body: filter });
    return this.request('POST', 'get_logs', { contract, body });
  }

  /** This agent's contracts on the node (an app sees those it may read). */
  async contracts(): Promise<ContractSummary[]> {
    return this.request('GET', 'get_contracts', { auth: await this.query('get_contracts') });
  }

  /** One of this agent's contracts: its summary ({} if the agent has no such contract). */
  async contract(contract: string): Promise<ContractSummary> {
    return this.request('GET', 'get_contract', { contract, auth: await this.query('get_contract', { contract }) });
  }

  /** The apps this agent connected, and what each may do. */
  async apps(): Promise<AppRecord[]> {
    return this.request('GET', 'get_apps', { auth: await this.query('get_apps') });
  }

  /** Records a consent the root signed, with the grants it needs (grantsOf), signed with it. */
  registerApp(consent: { consent: Consent; signature: Envelope },
    grants: { grant: Grant; signature: Envelope }[] = []): Promise<boolean> {
    return this.request('PUT', 'register_app', { body: { consent, grants } });
  }

  /** Records a device the root signed: a browser of an app (a new one, or another of one approved before). */
  registerDevice(device: { device: Device; signature: Envelope }): Promise<boolean> {
    return this.request('PUT', 'register_app', { body: { device } });
  }

  /** The message that makes the agent's copy of a contract public (or not), for the root to sign. */
  publishing(contract: string, isPublic: boolean): Publish {
    return { agent: this.agent, contract, public: isPublic, time: Date.now(), nonce: nonce() };
  }

  /**
   * Lets anyone read this agent's copy of a contract (public_read), or stops
   * it. The root signs; signature: its envelope, if signed already (in a batch).
   */
  async setPublic(contract: string, isPublic: boolean,
    signed: { publish: Publish; signature: Envelope } | null = null): Promise<boolean> {
    if (!signed) {
      if (!this.root) throw new IbcError('no root key to sign with');
      const publish = this.publishing(contract, isPublic);
      signed = { publish, signature: (await sign(this.root, 'Publish', publish)).envelope };
    }
    return this.request('PUT', 'set_public', { contract: signed.publish.contract, body: signed });
  }

  /** Disconnects an app (by its site), with all its browsers. The root signs. */
  async revokeApp(app: string): Promise<boolean> {
    const body = await this.query('revoke_app', { body: { app }, signer: this.root });
    return this.request('PUT', 'revoke_app', { body });
  }

  /**
   * Asks a member of a contract to let this agent join, and resolves with the
   * join's id once the member has it. source is the contract's Solidity
   * source (its files), as the agent read it: the members refuse the join if it is not
   * the contract's. The outcome arrives later on the event stream (onEvent):
   * a join_contract event for this id, with reply true or false and the
   * node's check of the source (source_check, reason). A guest takes no part
   * in consensus: this node sends its transactions and reads to the member's
   * node, its host.
   */
  async join(contract: string, memberUrl: string, memberAgent: Address,
    { source, guest = false, profile = '' }: { source: Sources; guest?: boolean; profile?: string }): Promise<string> {
    const body: Record<string, unknown> = { node: this.url, nodeKey: this.nodeKey, profile, sourceHash: sourceHashOf(source) };
    if (guest) Object.assign(body, { guest: true, host: memberAgent });
    const stx = await this.sign('join', contract, body);
    await this.connect(); // so the outcome is heard
    return this.request('PUT', 'join_contract', { body: { ...stx, partner: { address: memberUrl, agent: memberAgent } } });
  }

  /** Leaves a contract (no one removes another). Resolves with the decision. */
  async leave(contract: string): Promise<unknown> {
    const event = await this.submit('PUT', 'leave_contract', { body: await this.sign('leave', contract, {}) });
    return event.reply;
  }

  /**
   * Moves the agent's part in a contract to another node, or replaces a
   * compromised node key: node and nodeKey are the new node's URL and key.
   * Send it to the agent's current node, after registering the agent on the
   * new one; the new node then receives the contract's history from the
   * partners and takes over. Resolves with the decision. A guest cannot
   * rotate its key: it leaves and joins again. Only the root key signs it,
   * so IbcApp does not offer it.
   */
  async rotateKey(contract: string, node: string, nodeKey: Address): Promise<unknown> {
    const body = { node: node.replace(/\/+$/, ''), nodeKey };
    const event = await this.submit('PUT', 'rotate_key', { body: await this.sign('rotate_key', contract, body) });
    return event.reply;
  }

  /**
   * Tells a contract's partners that the agent's node, the same node with the
   * same key, now answers at node (by default, the URL this client talks to).
   * A partner or a guest sends one for each contract it has a part in, and
   * registers again with the new URL. Resolves with the decision: false if the
   * agent is neither a partner nor a guest of the contract. Only the root key
   * signs it, so IbcApp does not offer it: an app may not move a user's node.
   */
  async updateAddress(contract: string, node: string = this.url): Promise<unknown> {
    const event = await this.submit('PUT', 'update_address', { body: await this.sign('update_address', contract, { node }) });
    return event.reply;
  }

  /** Closes the event stream. */
  close(): void {
    const wasRunning = this.#running;
    this.#running = false;
    this.#controller?.abort(new IbcError('closed'));
    this.#wake?.();
    for (const { timer } of this.#pending.values()) clearTimeout(timer);
    this.#pending.clear();
    if (wasRunning || this.#ready) this.#stop(new IbcError('closed'));
  }
}

// Apps on other sites.

/**
 * What an app asks for a contract source when the user trusts it: public
 * asks to make the user's copies of its contracts public, or private again,
 * without asking (off unless asked); exclude lists functions (by name or
 * signature) the app wants the node to ask the user about each time, such as
 * payments or votes. Everything else is allowed: reads, every other function,
 * deploys, joins and leaves.
 */
export interface TrustSource {
  source: Sources;
  /** The contract in the source ("Name" or "path:Name"), if it has several. */
  contract?: string;
  public?: boolean;
  exclude?: string[];
}

/** A request to the node's approval page. */
export type ApprovalRequest =
  | { type: 'connect' }
  | { type: 'trust'; sources: TrustSource[] }
  | { type: 'deploy'; source: Sources; contract?: string; name?: string; constructor?: ConstructorArgs; protocol?: string; public?: boolean; exclude?: string[] }
  | { type: 'permit'; contract: string; public?: boolean; exclude?: string[] }
  | { type: 'call'; contract: string; method: string; values?: Record<string, unknown>; at?: Address }
  | { type: 'leave'; contract: string }
  | { type: 'read'; contract: string; method: string; values?: Record<string, unknown>; at?: Address }
  | { type: 'join'; contract: string; source: Sources; contractName?: string; memberNode: string; memberAgent: Address; guest?: boolean; public?: boolean; exclude?: string[] };

/** What the approval page answers: the agent, and the request's result. */
export interface ApprovalResult {
  agent: Address;
  contract?: string;
  sourceHash?: Hex;
  reply?: unknown;
  value?: unknown;
  /** For a join: its id. The outcome arrives later, as a join_contract event for it. */
  request?: string;
  /** Whether the user made the contract public (deploy, join, permit). */
  public?: boolean;
  [field: string]: unknown;
}

/**
 * Opens the user's node's approval page with a request, and resolves with its
 * answer. The user approves there with the root passkey. A browser opens the
 * page only on a user's click, so call this from a click handler.
 */
export function approve(nodeUrl: string, request: ApprovalRequest & { appKey: Hex; appName?: string }): Promise<ApprovalResult> {
  const node = new URL(nodeUrl).origin;
  // A new window for each request, so that an old approval page is never reused.
  // Centred on the app's window; without left and top the browser puts it in a corner.
  const width = 520, height = 720;
  const left = Math.round(window.screenX + (window.outerWidth - width) / 2);
  const top = Math.round(window.screenY + (window.outerHeight - height) / 2);
  const popup = window.open(`${node}/approve.html`, `ibc-approve-${nonce()}`,
    `width=${width},height=${height},left=${left},top=${top}`);
  if (!popup) return Promise.reject(new IbcError('the approval window was blocked'));
  return new Promise((resolve, reject) => {
    const onMessage = (e: MessageEvent) => {
      if (e.origin !== node || e.source !== popup) return;
      if (e.data?.type === 'ibc-ready') {
        if (!servesClient(e.data.apiVersion, e.data.minApiVersion)) {
          popup.close();
          done(versionError(node, e.data.apiVersion, e.data.minApiVersion));
        } else {
          popup.postMessage({ ...request, apiVersion: API_VERSION }, node);
        }
      } else if (e.data?.type === 'ibc-done') done(null, e.data.result);
      else if (e.data?.type === 'ibc-denied') done(new IbcError(e.data.reason || 'the user did not approve'));
    };
    const timer = setInterval(() => { if (popup.closed) done(new IbcError('the approval window was closed')); }, 500);
    function done(err: Error | null, result?: ApprovalResult) {
      clearInterval(timer);
      window.removeEventListener('message', onMessage);
      if (err) reject(err);
      else resolve(result!);
    }
    window.addEventListener('message', onMessage);
  });
}

/** What an app keeps: its key, its user's node, and the agent it acts for. */
interface Kept {
  node: string;
  key: P256Key;
  agent: Address | null;
}

/** Keeps an app's key and the agent it acts for in the app's own storage (IndexedDB). */
async function appStore(op: 'get' | 'put', value?: Kept): Promise<Kept | null> {
  const db = await new Promise<IDBDatabase>((resolve, reject) => {
    const open = indexedDB.open('ibc-app', 1);
    open.onupgradeneeded = () => open.result.createObjectStore('app');
    open.onsuccess = () => resolve(open.result);
    open.onerror = () => reject(open.error);
  });
  try {
    return await new Promise((resolve, reject) => {
      const store = db.transaction('app', op === 'get' ? 'readonly' : 'readwrite').objectStore('app');
      const req = op === 'get' ? store.get('current') : store.put(value, 'current');
      req.onsuccess = () => resolve((req.result as Kept | undefined) ?? null);
      req.onerror = () => reject(req.error);
    });
  } finally {
    db.close();
  }
}

/**
 * The client of an app on another site. The app has a key of its own, which
 * this browser keeps and cannot export; the user's node learns it when the
 * user first approves the app.
 *
 *   const app = await IbcApp.open('https://node.example', { name: 'Chat' });
 *   await app.trust([{ source }]);                       // on a click: the user approves, once
 *   const chat = await app.deploy({ source, constructor: { initialTopic: 'lunch' } });   // silent
 *   await app.write(chat, 'post', { text: 'hi' });       // silent
 */
export class IbcApp {
  readonly node: string;
  /** The app's name, which the node's page shows the user next to the app's site. */
  readonly name: string;
  /** The client the app uses once the user approved it; null before. */
  ibc: Ibc | null = null;
  #kept: Kept;

  /**
   * Opens the app's connection to the user's node, making the app's key the
   * first time. name is the app's name (at most 64 characters): the node's
   * page shows it to the user, with the app's site, when it asks them.
   */
  static async open(nodeUrl: string, { name = '' }: { name?: string } = {}): Promise<IbcApp> {
    if (name.length > 64) throw new IbcError('the app\'s name is longer than 64 characters');
    let kept = await appStore('get');
    if (!kept || kept.node !== new URL(nodeUrl).origin) {
      kept = { node: new URL(nodeUrl).origin, key: await newP256Key(), agent: null };
      await appStore('put', kept);
    }
    const app = new IbcApp(kept, name);
    if (kept.agent) await app.#connect(kept.agent);
    return app;
  }

  private constructor(kept: Kept, name: string) {
    this.#kept = kept;
    this.node = kept.node;
    this.name = name;
  }

  /** The agent the app acts for, once the user approved it; null before. */
  get agent(): Address | null {
    return this.#kept.agent;
  }

  async #connect(agent: Address): Promise<void> {
    if (this.#kept.agent !== agent) {
      this.#kept.agent = agent;
      await appStore('put', this.#kept);
    }
    this.ibc ??= await Ibc.connect(this.node, { agent, appKey: this.#kept.key });
  }

  async #approve(request: ApprovalRequest): Promise<ApprovalResult> {
    const result = await approve(this.node, {
      ...request, appKey: toHex(this.#kept.key.publicKey), ...(this.name ? { appName: this.name } : {}),
    });
    if (result?.agent) await this.#connect(result.agent);
    return result;
  }

  /**
   * Asks the user who they are: the node's page signs the user in (or creates
   * their identity), and connects this app, with no permissions. Resolves
   * with the user's agent id. Other requests connect the app too; this one
   * only asks for that.
   */
  async connect(): Promise<Address> {
    const { agent } = await this.#approve({ type: 'connect' });
    return agent;
  }

  /**
   * Asks the user, once, to trust the app with these contract sources: one
   * approval on the node's page. Then the app reads, calls the functions it
   * did not exclude, deploys the sources and joins and leaves their
   * contracts, without asking again. The page shows the details for the user
   * to review or change: the user may leave a source out, or not let the app
   * create, join or leave contracts at all. The result lists the sources the
   * user included; none if the user made everything manual (the app is then
   * only connected, and asks each time). Call it from a click handler.
   */
  async trust(sources: TrustSource[]): Promise<ApprovalResult> {
    return this.#approve({ type: 'trust', sources });
  }

  /**
   * Deploys a contract from Solidity source: silently if the user trusts the
   * app with this source, and otherwise on the node's page, where the user
   * approves the deploy and the app's permissions for the source (public and
   * exclude, as for trust). The user's node compiles it. Resolves with the
   * contract's id.
   */
  async deploy(input: {
    source: Sources; contract?: string; name?: string; constructor?: ConstructorArgs; protocol?: string; public?: boolean; exclude?: string[];
  }): Promise<string> {
    const { source, contract = '', name, protocol } = input;
    if (this.ibc) {
      try {
        return await this.ibc.deploySilently({
          source, contract, name, constructor: ctorOf(input), protocol, ...(input.public === true ? { public: true } : {}),
        });
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    return (await this.#approve({
      type: 'deploy', source, contract, name, constructor: ctorOf(input), protocol, public: input.public === true,
      ...(input.exclude ? { exclude: input.exclude } : {}),
    })).contract!;
  }

  /**
   * Asks the user for permissions on an existing contract (one the agent
   * joined); with { public }, proposes to let anyone read it, or to stop it;
   * exclude, as for trust.
   */
  async permit(contract: string, options: { public?: boolean; exclude?: string[] } = {}): Promise<ApprovalResult> {
    return this.#approve({
      type: 'permit', contract, ...(typeof options.public === 'boolean' ? { public: options.public } : {}),
      ...(options.exclude ? { exclude: options.exclude } : {}),
    });
  }

  /**
   * Joins a contract, through a member's node; as a guest with { guest: true }.
   * source is the contract's Solidity source (its files), as the app expects
   * it. If the user trusts the app with this source, the node joins silently,
   * naming only the source's hash, and the members refuse the join if the
   * contract is of another source. Otherwise the user reads the source on the
   * node's page and signs the join, with the app's permissions for the source
   * (public and exclude, as for trust; a guest keeps no copy to make public):
   * one approval. Resolves with the join's id once it is sent; the outcome
   * arrives later, as a join_contract event for that id (onEvent), with reply
   * true or false, and the user's node's check of the source (source_check,
   * reason). contractName names the contract in the source ("Name" or
   * "path:Name"), for the page to show its functions; it may be left out if
   * the source has only one deployable contract.
   */
  async join(contract: string, memberNode: string, memberAgent: Address,
    { source, contractName, guest = false, public: isPublic = false, exclude }:
    { source: Sources; contractName?: string; guest?: boolean; public?: boolean; exclude?: string[] }): Promise<string> {
    if (this.ibc) {
      try {
        const id = await this.ibc.joinSilently(contract, memberNode, memberAgent,
          { sourceHash: sourceHashOf(source), guest, ...(isPublic ? { public: true } : {}) });
        if (id === null) throw new IbcError('you are in this contract already');
        return id;
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    return (await this.#approve({
      type: 'join', contract, source, memberNode, memberAgent, guest, public: isPublic,
      ...(contractName ? { contractName } : {}), ...(exclude ? { exclude } : {}),
    })).request!;
  }

  /**
   * Leaves a contract: silently if the user trusts the app with this
   * source, and otherwise on the node's page. Resolves with the decision.
   */
  async leave(contract: string): Promise<unknown> {
    if (this.ibc) {
      try {
        return await this.ibc.leaveSilently(contract);
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    const { reply, error } = await this.#approve({ type: 'leave', contract });
    if (typeof error === 'string' && error) throw new IbcError(error);
    return reply;
  }

  /**
   * Makes the user's copy of a contract public, or private again: silently
   * if the user trusts the app with this, and otherwise on the node's page.
   * Resolves with the new setting.
   */
  async setPublic(contract: string, isPublic: boolean): Promise<boolean> {
    if (this.ibc) {
      try {
        return await this.ibc.setPublicSilently(contract, isPublic);
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    return (await this.permit(contract, { public: isPublic })).public === isPublic;
  }

  /**
   * Reads silently if the user allowed it, and otherwise asks the user. at:
   * a contract in the agreement's world (default: the root contract).
   */
  async read(contract: string, method: string, values: Record<string, unknown> = {}, { at }: CallOptions = {}): Promise<unknown> {
    if (this.ibc) {
      try {
        return await this.ibc.read(contract, method, values, { at });
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    return readValue((await this.#approve({ type: 'read', contract, method, values, ...(at ? { at } : {}) })).value);
  }

  /**
   * The events a contract emitted (see Ibc.logs), for a contract the app has
   * a permission for.
   */
  async logs(contract: string, filter: LogFilter = {}): Promise<LogPage> {
    if (!this.ibc) throw new IbcError('not approved yet');
    return this.ibc.logs(contract, filter);
  }

  /**
   * Writes silently if the user allowed this function, and otherwise asks
   * the user. at: a contract in the agreement's world (default: the root
   * contract).
   */
  async write(contract: string, method: string, values: Record<string, unknown> = {}, { at }: CallOptions = {}): Promise<unknown> {
    if (this.ibc) {
      try {
        return await this.ibc.writeSilently(contract, method, values, { at });
      } catch (err) {
        if (!needsApproval(err)) throw err;
      }
    }
    const { reply, error } = await this.#approve({ type: 'call', contract, method, values, ...(at ? { at } : {}) });
    if (typeof error === 'string' && error) throw new IbcError(error);
    return reply;
  }

  /**
   * Calls fn(event) for every event of the contracts the app may read, and
   * opens the event stream, which then stays open (it reconnects by itself).
   * Returns a function that stops it.
   */
  onEvent(fn: (event: IbcEvent) => void): () => void {
    if (!this.ibc) throw new IbcError('not approved yet');
    void this.ibc.connect();
    return this.ibc.onEvent(fn);
  }

  /**
   * Calls fn(status, error) whenever the event stream opens, breaks, reconnects
   * or closes (see StreamStatus). Returns a function that stops it.
   */
  onStatus(fn: (status: StreamStatus, error?: Error) => void): () => void {
    if (!this.ibc) throw new IbcError('not approved yet');
    return this.ibc.onStatus(fn);
  }

  /** The event stream's state. */
  get streamStatus(): StreamStatus {
    return this.ibc?.streamStatus ?? 'closed';
  }
}
