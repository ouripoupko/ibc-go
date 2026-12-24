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
import { newP256Key, newTransaction, nonce, now, p256Signer, sign, sourceHashOf, toHex, } from './keys.js';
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
export function servesClient(apiVersion, minApiVersion) {
    if (typeof apiVersion !== 'number' || !Number.isInteger(apiVersion))
        return false;
    const min = typeof minApiVersion === 'number' && Number.isInteger(minApiVersion) ? minApiVersion : apiVersion;
    return min <= API_VERSION && API_VERSION <= apiVersion;
}
function versionError(node, apiVersion, minApiVersion) {
    const max = typeof apiVersion === 'number' ? apiVersion : 0;
    const min = typeof minApiVersion === 'number' ? minApiVersion : max;
    const speaks = min === max ? `API version ${max}` : `API versions ${min} to ${max}`;
    return new IbcError(`the node at ${node} speaks ${speaks}; this client speaks ${API_VERSION}`);
}
export class IbcError extends Error {
    name = 'IbcError';
}
/**
 * A read's value: the node answers a read the contract failed (a revert, a
 * wrong argument, an unknown function) with { error }, which this throws.
 */
function readValue(reply) {
    if (reply && typeof reply === 'object' && !Array.isArray(reply)) {
        const keys = Object.keys(reply);
        if (keys.length === 1 && keys[0] === 'error')
            throw new IbcError(String(reply.error));
    }
    return reply;
}
/** Does an error mean the user must approve on the node's page? */
export const needsApproval = (err) => /needs your approval|nor an app it connected/.test(err?.message ?? '');
/** An indexed address or unsigned integer as a topic, for a LogFilter. */
export function topic(value) {
    const hex = typeof value === 'string' ? value.replace(/^0x/i, '') : BigInt(value).toString(16);
    if (hex.length > 64 || !/^[0-9a-fA-F]*$/.test(hex))
        throw new IbcError(`${value} is not an address or a uint256`);
    return `0x${hex.toLowerCase().padStart(64, '0')}`;
}
/** The node refused the stream (a bad query, or an app the user has not approved): reconnecting would not help. */
class StreamRefused extends IbcError {
}
/** A parameter's canonical type, as signatures write it: tuples as (types). */
function canonicalType(p) {
    return p.type.startsWith('tuple') ? `(${(p.components ?? []).map(canonicalType).join(',')})${p.type.slice(5)}` : p.type;
}
/** A call in words, for a page to show while it is signed: "increment 5". */
export function describe(what, values = {}) {
    return [what, ...Object.values(values).map((v) => (typeof v === 'string' ? v : JSON.stringify(v)))].join(' ');
}
/** A function's signature, as grants and consents name it: "pay(address,uint256)". */
export function signatureOf(item) {
    return `${item.name}(${(item.inputs ?? []).map(canonicalType).join(',')})`;
}
/** Whether a function only reads (view or pure). */
export const isReadFunction = (item) => item.stateMutability === 'view' || item.stateMutability === 'pure';
/** The functions of a source, by signature: each once, with the contracts that have it. */
export function functionsOf(abis) {
    const bySig = new Map();
    for (const [name, abi] of Object.entries(abis ?? {}).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))) {
        for (const item of abi ?? []) {
            if (item.type !== 'function')
                continue;
            const signature = signatureOf(item);
            const f = bySig.get(signature);
            if (f)
                f.contracts.push(name);
            else
                bySig.set(signature, { item, signature, contracts: [name] });
        }
    }
    return [...bySig.values()];
}
/**
 * A function of a source by its signature ("pay(address,uint256)"), or by
 * its name if only one function of the source has that name.
 */
export function functionOf(abis, nameOrSignature) {
    const all = functionsOf(abis);
    const found = nameOrSignature.includes('(')
        ? all.filter((f) => f.signature === nameOrSignature)
        : all.filter((f) => f.item.name === nameOrSignature);
    if (found.length === 1)
        return found[0];
    if (found.length === 0)
        throw new IbcError(`unknown method "${nameOrSignature}"`);
    throw new IbcError(`the source has several functions named ${nameOrSignature} (${found.map((f) => f.signature).join(', ')}): name it by its signature`);
}
/** The constructor's arguments given in o: its own `constructor` property, or none. */
function ctorOf(o) {
    return Object.hasOwn(o, 'constructor') ? o.constructor : {};
}
export class Ibc {
    url;
    agent;
    root;
    appKey;
    /** The node's key, which the agent's registration authorizes. */
    nodeKey = '';
    /**
     * The newest protocol version the node runs (0: a node from before
     * versions). A deploy names it: the contract runs by those rules.
     */
    protocolVersion = 0;
    #pending = new Map();
    #inFlight = new Set(); // per request being sent: the events that arrive meanwhile
    #listeners = new Set();
    // The event stream.
    #status = 'closed';
    #statusListeners = new Set();
    #running = false; // the stream should be open: reconnect when it breaks
    #controller = null; // the open attempt or connection
    #wake = null; // ends the wait before the next attempt
    #ready = null;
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
    static async connect(url, { agent, root, appKey }) {
        const ibc = new Ibc(url, agent);
        ibc.root = root;
        ibc.appKey = appKey;
        const info = await ibc.request('GET', 'node_info', { agent: '' });
        if (!servesClient(info.apiVersion, info.minApiVersion))
            throw versionError(ibc.url, info.apiVersion, info.minApiVersion);
        ibc.nodeKey = info.nodeKey;
        if (Number.isInteger(info.protocolVersion) && info.protocolVersion > 0)
            ibc.protocolVersion = info.protocolVersion;
        return ibc;
    }
    /** What a node knows of a registered agent: { agent, rootKey, rootScheme, credential }. */
    static async agentInfo(url, { agent = '', credential = '' }) {
        const base = url.replace(/\/+$/, '');
        const path = agent ? `/${agent}` : '';
        const res = await fetch(`${base}/ibc/app${path}?action=agent_info${credential ? `&credential=${credential}` : ''}`);
        const reply = await res.json();
        if (reply?.message)
            throw new IbcError(reply.message);
        return reply;
    }
    /**
     * An anonymous read of a public contract: a view or pure function of the
     * agent's copy, if the agent lets anyone read it. No key and no signature;
     * the function runs with msg.sender the zero address.
     */
    static async publicRead(url, agent, contract, method, values = {}, { at } = {}) {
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
    constructor(url, agent) {
        this.url = url.replace(/\/+$/, '');
        this.agent = agent;
    }
    /** One request to /ibc/app. Returns the decoded JSON reply. auth is a signed query for the URL. */
    async request(verb, action, { agent = this.agent, contract = '', method = '', body, auth } = {}) {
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
    async sign(kind, contract, body, label) {
        if (!this.root)
            throw new IbcError('no root key to sign with');
        const tx = newTransaction({ contract, kind, agent: this.agent, body: JSON.stringify(body) }, await this.frontier(kind === 'deploy' ? '' : contract));
        const { envelope } = await sign(this.root, 'Transaction', tx, label);
        return { tx, signature: envelope };
    }
    /**
     * What goes in the agent's next transaction in contract (none: a deploy):
     * the pointers of the DAG of the agent's transactions, and the contract's
     * source hash. Only the agent may ask: apps never sign transactions.
     */
    async frontier(contract = '') {
        return this.request('GET', 'get_frontier', { contract, auth: await this.query('get_frontier', { contract }) });
    }
    /**
     * Signs a query to the node, with the app key (silently) or else the root.
     * A query is accepted once, within a minute of signing.
     */
    async query(action, { contract = '', body, signer } = {}) {
        const query = {
            agent: this.agent, action, target: this.agent, contract,
            body: body === undefined ? '' : JSON.stringify(body),
            time: now(), nonce: nonce(),
        };
        const s = signer ?? (this.appKey ? p256Signer(this.appKey) : this.root);
        if (!s)
            throw new IbcError('no key to sign a query with');
        const { envelope } = await sign(s, 'Query', query);
        return { query, signature: envelope };
    }
    /** The event stream's state. */
    get streamStatus() {
        return this.#status;
    }
    /**
     * Calls fn(status, error) whenever the event stream's state changes; error
     * says why it is reconnecting or closed. Returns a function that stops it.
     */
    onStatus(fn) {
        this.#statusListeners.add(fn);
        return () => { this.#statusListeners.delete(fn); };
    }
    #setStatus(status, error) {
        if (status === this.#status && !error)
            return;
        this.#status = status;
        for (const fn of this.#statusListeners)
            fn(status, error);
    }
    /**
     * Opens the event stream, and keeps it open: if it breaks, the client opens
     * it again (see StreamStatus). Resolves once it is open; rejects if the node
     * refuses it, or if close() is called first. While the network is down, it
     * waits.
     */
    connect() {
        if (this.#status === 'open')
            return Promise.resolve();
        if (!this.#ready) {
            let resolve;
            let reject;
            const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
            promise.catch(() => { }); // a caller may not wait for it
            this.#ready = { promise, resolve, reject };
        }
        const { promise } = this.#ready;
        if (!this.#running)
            void this.#run();
        return promise;
    }
    /** Whether the stream can be opened again without asking the user (a passkey asks). */
    #silent() {
        return Boolean(this.appKey) || (this.root !== undefined && this.root.scheme !== 'webauthn');
    }
    /** Keeps the stream open until close(), or until it cannot be. */
    async #run() {
        this.#running = true;
        this.#setStatus('connecting');
        let failures = 0;
        while (this.#running) {
            let error;
            try {
                await this.#open(() => {
                    failures = 0;
                    this.#setStatus('open');
                    this.#ready?.resolve();
                    this.#ready = null;
                });
                error = new IbcError('the node closed the event stream');
            }
            catch (err) {
                error = err;
            }
            if (!this.#running)
                return;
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
            await new Promise((resolve) => {
                const timer = setTimeout(resolve, delay);
                this.#wake = () => { clearTimeout(timer); resolve(); };
            });
            this.#wake = null;
        }
    }
    /** Ends the stream for good: the waiters of connect() are told why. */
    #stop(error) {
        this.#running = false;
        this.#setStatus('closed', error);
        this.#ready?.reject(error);
        this.#ready = null;
    }
    /** Opens the stream once and reads it until it ends; calls opened() when the node has subscribed us. */
    async #open(opened) {
        const controller = new AbortController();
        this.#controller = controller;
        let silentTimer;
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
                if (done)
                    return; // the node closed it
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
                    if (data)
                        this.#dispatch(JSON.parse(data));
                }
            }
        }
        catch (err) {
            // An abort's reason says why: silence, or close().
            throw controller.signal.aborted && controller.signal.reason instanceof Error ? controller.signal.reason : err;
        }
        finally {
            clearTimeout(silentTimer);
            if (this.#controller === controller)
                this.#controller = null;
        }
    }
    #dispatch(event) {
        for (const listener of this.#listeners)
            listener(event);
        const waiter = this.#pending.get(event.request);
        if (waiter) {
            this.#pending.delete(event.request);
            clearTimeout(waiter.timer);
            waiter.resolve(event);
        }
        else {
            for (const seen of this.#inFlight)
                seen.push(event);
        }
    }
    /** Calls fn(event) for every event on the stream. Returns a function that stops it. */
    onEvent(fn) {
        this.#listeners.add(fn);
        return () => { this.#listeners.delete(fn); };
    }
    /** Sends a request whose result arrives on the event stream, and waits for that event. */
    async submit(verb, action, options, timeoutMs = 60000) {
        await this.connect();
        // The request's id comes back in the reply, but its outcome can arrive on
        // the stream before the reply does: collect events while the request is
        // in flight, and look for the outcome among them.
        const seen = [];
        this.#inFlight.add(seen);
        let id;
        try {
            id = await this.request(verb, action, options);
        }
        finally {
            this.#inFlight.delete(seen);
        }
        if (id === null)
            throw new IbcError(`${action}: nothing to do`);
        const early = seen.find((event) => event.request === id);
        if (early)
            return early;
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
    registration(credential = '0x') {
        return { agent: this.agent, node: this.url, nodeKey: this.nodeKey, credential, nonce: nonce() };
    }
    /** Registers this agent. signature: the root's envelope, if signed already (in a batch). */
    async register(registration = this.registration(), signature = null) {
        if (!signature) {
            if (!this.root)
                throw new IbcError('no root key to sign with');
            ({ envelope: signature } = await sign(this.root, 'Registration', registration));
        }
        const event = await this.submit('PUT', 'register_agent', { body: { registration, signature } });
        return event.reply;
    }
    /** Is this agent registered on the node? */
    exists() {
        return this.request('GET', 'is_exist_agent');
    }
    /**
     * Compiles Solidity source on the node: its files, by path, which import
     * each other by those paths (nothing else is fetched). contract names the
     * contract to deploy, "Name" or "path:Name"; it may be left out if the
     * source has only one deployable contract.
     */
    compile(source, contract = '') {
        return this.request('POST', 'compile', { agent: '', body: { source, contract } });
    }
    /**
     * ABI-encodes values for one ABI item, on the node: a function's calldata,
     * or a constructor's arguments.
     */
    async encode(item, values = {}) {
        return (await this.request('POST', 'encode', { agent: '', body: { abi: item, values } })).data;
    }
    #abis = new Map(); // contract id -> the ABIs its deploy carries
    /** The ABIs of a contract's source, as its deploy carries them. */
    async abis(contract) {
        let abis = this.#abis.get(contract);
        if (!abis) {
            abis = (await this.contract(contract)).abis;
            if (!abis)
                throw new IbcError(`no contract ${contract} here`);
            this.#abis.set(contract, abis);
        }
        return abis;
    }
    /** The calldata of a call of method (a name or a signature) of a contract's source. */
    async calldata(contract, method, values = {}) {
        return this.encode(functionOf(await this.abis(contract), method).item, values);
    }
    /** The deploy transaction's body, for a compiled contract; the node encodes the constructor's arguments. */
    async deployBody(input) {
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
    async deploy(contract, tx = null) {
        if (!tx && !contract)
            throw new IbcError('nothing to deploy');
        const body = tx ?? await this.sign('deploy', '', await this.deployBody(contract), describe(`deploy ${contract.name}`, ctorOf(contract)));
        const event = await this.submit('PUT', 'deploy_contract', { body });
        if (event.reply !== true)
            throw new IbcError(`deploy failed: ${String(event.reply)}`);
        return event.contract;
    }
    /**
     * A transaction signed by the root key: changes the agreement's state.
     * method is a function of the contract's source, by name or signature; it
     * runs on the root contract, or on the contract at `at`. Resolves with the
     * function's return value; rejects with the revert reason.
     */
    async write(contract, method, values = {}, { at } = {}) {
        const { item } = functionOf(await this.abis(contract), method);
        const data = await this.encode(item, values);
        return this.#result(await this.submit('POST', 'contract_write', { contract, body: await this.sign('call', contract, at ? { to: at, data } : { data }, describe(item.name ?? method, values)) }));
    }
    /**
     * A deploy the node signs silently, if the user lets this app deploy this
     * source: the node compiles it, and encodes the constructor's arguments.
     * Resolves with the contract's id once it is live. public: makes the
     * user's copy public once live, if the user lets this app (otherwise it
     * needs the user); unset, private.
     */
    async deploySilently(input) {
        const { source, contract = '', name = '', protocol = '' } = input;
        const body = await this.query('deploy_contract', {
            body: { source, contract, name, constructor: ctorOf(input), protocol, ...(typeof input.public === 'boolean' ? { public: input.public } : {}) },
        });
        const event = await this.submit('PUT', 'deploy_contract', { body });
        if (event.reply !== true)
            throw new IbcError(`deploy failed: ${String(event.reply)}`);
        return event.contract;
    }
    /**
     * A join the node signs silently, if the user lets this app join contracts
     * of this source: sourceHash is the hash of the source the app expects the
     * contract to be of (sourceHashOf); the members refuse the join if it is
     * another. Resolves with the join's id; the outcome arrives later, as a
     * join_contract event for it (onEvent). null: the agent has the contract.
     * public: as for deploySilently.
     */
    async joinSilently(contract, memberUrl, memberAgent, { sourceHash, guest = false, profile = '', public: isPublic }) {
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
    async leaveSilently(contract) {
        const body = await this.query('leave_contract', { contract, body: {} });
        return this.#result(await this.submit('PUT', 'leave_contract', { contract, body }));
    }
    /**
     * Makes the agent's copy of a contract public, or private again, if the
     * user lets this app do it for this source. Resolves with the new setting.
     */
    async setPublicSilently(contract, isPublic) {
        const body = await this.query('set_public', { contract, body: { public: isPublic } });
        return this.request('PUT', 'set_public', { contract, body });
    }
    /** A call the node signs silently, if the user allowed this app this function. */
    async writeSilently(contract, method, values = {}, { at } = {}) {
        const body = await this.query('contract_write', { contract, body: { method, values, ...(at ? { to: at } : {}) } });
        return this.#result(await this.submit('POST', 'contract_write', { contract, body }));
    }
    #result(event) {
        if (event.error)
            throw new IbcError(event.error);
        return event.reply;
    }
    /**
     * A read of a view or pure function, on the root contract or on the
     * contract at `at`: returns its result, at once.
     */
    async read(contract, method, values = {}, { at, signer } = {}) {
        const body = await this.query('contract_read', { contract, body: { method, values, ...(at ? { to: at } : {}) }, signer });
        return readValue(await this.request('POST', 'contract_read', { contract, body }));
    }
    /**
     * The events a contract emitted, oldest first: one page of those that
     * pass the filter. To follow new ones, ask again from page.next, or listen
     * to the event stream.
     */
    async logs(contract, filter = {}) {
        const body = await this.query('get_logs', { contract, body: filter });
        return this.request('POST', 'get_logs', { contract, body });
    }
    /** This agent's contracts on the node (an app sees those it may read). */
    async contracts() {
        return this.request('GET', 'get_contracts', { auth: await this.query('get_contracts') });
    }
    /** One of this agent's contracts: its summary ({} if the agent has no such contract). */
    async contract(contract) {
        return this.request('GET', 'get_contract', { contract, auth: await this.query('get_contract', { contract }) });
    }
    /** The apps this agent connected, and what each may do. */
    async apps() {
        return this.request('GET', 'get_apps', { auth: await this.query('get_apps') });
    }
    /** Records a consent the root signed, with the grants it needs (grantsOf), signed with it. */
    registerApp(consent, grants = []) {
        return this.request('PUT', 'register_app', { body: { consent, grants } });
    }
    /** Records a device the root signed: a browser of an app (a new one, or another of one approved before). */
    registerDevice(device) {
        return this.request('PUT', 'register_app', { body: { device } });
    }
    /** The message that makes the agent's copy of a contract public (or not), for the root to sign. */
    publishing(contract, isPublic) {
        return { agent: this.agent, contract, public: isPublic, time: Date.now(), nonce: nonce() };
    }
    /**
     * Lets anyone read this agent's copy of a contract (public_read), or stops
     * it. The root signs; signature: its envelope, if signed already (in a batch).
     */
    async setPublic(contract, isPublic, signed = null) {
        if (!signed) {
            if (!this.root)
                throw new IbcError('no root key to sign with');
            const publish = this.publishing(contract, isPublic);
            signed = { publish, signature: (await sign(this.root, 'Publish', publish)).envelope };
        }
        return this.request('PUT', 'set_public', { contract: signed.publish.contract, body: signed });
    }
    /** Disconnects an app (by its site), with all its browsers. The root signs. */
    async revokeApp(app) {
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
    async join(contract, memberUrl, memberAgent, { source, guest = false, profile = '' }) {
        const body = { node: this.url, nodeKey: this.nodeKey, profile, sourceHash: sourceHashOf(source) };
        if (guest)
            Object.assign(body, { guest: true, host: memberAgent });
        const stx = await this.sign('join', contract, body);
        await this.connect(); // so the outcome is heard
        return this.request('PUT', 'join_contract', { body: { ...stx, partner: { address: memberUrl, agent: memberAgent } } });
    }
    /** Leaves a contract (no one removes another). Resolves with the decision. */
    async leave(contract) {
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
    async rotateKey(contract, node, nodeKey) {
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
    async updateAddress(contract, node = this.url) {
        const event = await this.submit('PUT', 'update_address', { body: await this.sign('update_address', contract, { node }) });
        return event.reply;
    }
    /** Closes the event stream. */
    close() {
        const wasRunning = this.#running;
        this.#running = false;
        this.#controller?.abort(new IbcError('closed'));
        this.#wake?.();
        for (const { timer } of this.#pending.values())
            clearTimeout(timer);
        this.#pending.clear();
        if (wasRunning || this.#ready)
            this.#stop(new IbcError('closed'));
    }
}
/**
 * Opens the user's node's approval page with a request, and resolves with its
 * answer. The user approves there with the root passkey. A browser opens the
 * page only on a user's click, so call this from a click handler.
 */
export function approve(nodeUrl, request) {
    const node = new URL(nodeUrl).origin;
    // A new window for each request, so that an old approval page is never reused.
    // Centred on the app's window; without left and top the browser puts it in a corner.
    const width = 520, height = 720;
    const left = Math.round(window.screenX + (window.outerWidth - width) / 2);
    const top = Math.round(window.screenY + (window.outerHeight - height) / 2);
    const popup = window.open(`${node}/approve.html`, `ibc-approve-${nonce()}`, `width=${width},height=${height},left=${left},top=${top}`);
    if (!popup)
        return Promise.reject(new IbcError('the approval window was blocked'));
    return new Promise((resolve, reject) => {
        const onMessage = (e) => {
            if (e.origin !== node || e.source !== popup)
                return;
            if (e.data?.type === 'ibc-ready') {
                if (!servesClient(e.data.apiVersion, e.data.minApiVersion)) {
                    popup.close();
                    done(versionError(node, e.data.apiVersion, e.data.minApiVersion));
                }
                else {
                    popup.postMessage({ ...request, apiVersion: API_VERSION }, node);
                }
            }
            else if (e.data?.type === 'ibc-done')
                done(null, e.data.result);
            else if (e.data?.type === 'ibc-denied')
                done(new IbcError(e.data.reason || 'the user did not approve'));
        };
        const timer = setInterval(() => { if (popup.closed)
            done(new IbcError('the approval window was closed')); }, 500);
        function done(err, result) {
            clearInterval(timer);
            window.removeEventListener('message', onMessage);
            if (err)
                reject(err);
            else
                resolve(result);
        }
        window.addEventListener('message', onMessage);
    });
}
/** Keeps an app's key and the agent it acts for in the app's own storage (IndexedDB). */
async function appStore(op, value) {
    const db = await new Promise((resolve, reject) => {
        const open = indexedDB.open('ibc-app', 1);
        open.onupgradeneeded = () => open.result.createObjectStore('app');
        open.onsuccess = () => resolve(open.result);
        open.onerror = () => reject(open.error);
    });
    try {
        return await new Promise((resolve, reject) => {
            const store = db.transaction('app', op === 'get' ? 'readonly' : 'readwrite').objectStore('app');
            const req = op === 'get' ? store.get('current') : store.put(value, 'current');
            req.onsuccess = () => resolve(req.result ?? null);
            req.onerror = () => reject(req.error);
        });
    }
    finally {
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
    node;
    /** The app's name, which the node's page shows the user next to the app's site. */
    name;
    /** The client the app uses once the user approved it; null before. */
    ibc = null;
    #kept;
    /**
     * Opens the app's connection to the user's node, making the app's key the
     * first time. name is the app's name (at most 64 characters): the node's
     * page shows it to the user, with the app's site, when it asks them.
     */
    static async open(nodeUrl, { name = '' } = {}) {
        if (name.length > 64)
            throw new IbcError('the app\'s name is longer than 64 characters');
        let kept = await appStore('get');
        if (!kept || kept.node !== new URL(nodeUrl).origin) {
            kept = { node: new URL(nodeUrl).origin, key: await newP256Key(), agent: null };
            await appStore('put', kept);
        }
        const app = new IbcApp(kept, name);
        if (kept.agent)
            await app.#connect(kept.agent);
        return app;
    }
    constructor(kept, name) {
        this.#kept = kept;
        this.node = kept.node;
        this.name = name;
    }
    /** The agent the app acts for, once the user approved it; null before. */
    get agent() {
        return this.#kept.agent;
    }
    async #connect(agent) {
        if (this.#kept.agent !== agent) {
            this.#kept.agent = agent;
            await appStore('put', this.#kept);
        }
        this.ibc ??= await Ibc.connect(this.node, { agent, appKey: this.#kept.key });
    }
    async #approve(request) {
        const result = await approve(this.node, {
            ...request, appKey: toHex(this.#kept.key.publicKey), ...(this.name ? { appName: this.name } : {}),
        });
        if (result?.agent)
            await this.#connect(result.agent);
        return result;
    }
    /**
     * Asks the user who they are: the node's page signs the user in (or creates
     * their identity), and connects this app, with no permissions. Resolves
     * with the user's agent id. Other requests connect the app too; this one
     * only asks for that.
     */
    async connect() {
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
    async trust(sources) {
        return this.#approve({ type: 'trust', sources });
    }
    /**
     * Deploys a contract from Solidity source: silently if the user trusts the
     * app with this source, and otherwise on the node's page, where the user
     * approves the deploy and the app's permissions for the source (public and
     * exclude, as for trust). The user's node compiles it. Resolves with the
     * contract's id.
     */
    async deploy(input) {
        const { source, contract = '', name, protocol } = input;
        if (this.ibc) {
            try {
                return await this.ibc.deploySilently({
                    source, contract, name, constructor: ctorOf(input), protocol, ...(input.public === true ? { public: true } : {}),
                });
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        return (await this.#approve({
            type: 'deploy', source, contract, name, constructor: ctorOf(input), protocol, public: input.public === true,
            ...(input.exclude ? { exclude: input.exclude } : {}),
        })).contract;
    }
    /**
     * Asks the user for permissions on an existing contract (one the agent
     * joined); with { public }, proposes to let anyone read it, or to stop it;
     * exclude, as for trust.
     */
    async permit(contract, options = {}) {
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
    async join(contract, memberNode, memberAgent, { source, contractName, guest = false, public: isPublic = false, exclude }) {
        if (this.ibc) {
            try {
                const id = await this.ibc.joinSilently(contract, memberNode, memberAgent, { sourceHash: sourceHashOf(source), guest, ...(isPublic ? { public: true } : {}) });
                if (id === null)
                    throw new IbcError('you are in this contract already');
                return id;
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        return (await this.#approve({
            type: 'join', contract, source, memberNode, memberAgent, guest, public: isPublic,
            ...(contractName ? { contractName } : {}), ...(exclude ? { exclude } : {}),
        })).request;
    }
    /**
     * Leaves a contract: silently if the user trusts the app with this
     * source, and otherwise on the node's page. Resolves with the decision.
     */
    async leave(contract) {
        if (this.ibc) {
            try {
                return await this.ibc.leaveSilently(contract);
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        const { reply, error } = await this.#approve({ type: 'leave', contract });
        if (typeof error === 'string' && error)
            throw new IbcError(error);
        return reply;
    }
    /**
     * Makes the user's copy of a contract public, or private again: silently
     * if the user trusts the app with this, and otherwise on the node's page.
     * Resolves with the new setting.
     */
    async setPublic(contract, isPublic) {
        if (this.ibc) {
            try {
                return await this.ibc.setPublicSilently(contract, isPublic);
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        return (await this.permit(contract, { public: isPublic })).public === isPublic;
    }
    /**
     * Reads silently if the user allowed it, and otherwise asks the user. at:
     * a contract in the agreement's world (default: the root contract).
     */
    async read(contract, method, values = {}, { at } = {}) {
        if (this.ibc) {
            try {
                return await this.ibc.read(contract, method, values, { at });
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        return readValue((await this.#approve({ type: 'read', contract, method, values, ...(at ? { at } : {}) })).value);
    }
    /**
     * The events a contract emitted (see Ibc.logs), for a contract the app has
     * a permission for.
     */
    async logs(contract, filter = {}) {
        if (!this.ibc)
            throw new IbcError('not approved yet');
        return this.ibc.logs(contract, filter);
    }
    /**
     * Writes silently if the user allowed this function, and otherwise asks
     * the user. at: a contract in the agreement's world (default: the root
     * contract).
     */
    async write(contract, method, values = {}, { at } = {}) {
        if (this.ibc) {
            try {
                return await this.ibc.writeSilently(contract, method, values, { at });
            }
            catch (err) {
                if (!needsApproval(err))
                    throw err;
            }
        }
        const { reply, error } = await this.#approve({ type: 'call', contract, method, values, ...(at ? { at } : {}) });
        if (typeof error === 'string' && error)
            throw new IbcError(error);
        return reply;
    }
    /**
     * Calls fn(event) for every event of the contracts the app may read, and
     * opens the event stream, which then stays open (it reconnects by itself).
     * Returns a function that stops it.
     */
    onEvent(fn) {
        if (!this.ibc)
            throw new IbcError('not approved yet');
        void this.ibc.connect();
        return this.ibc.onEvent(fn);
    }
    /**
     * Calls fn(status, error) whenever the event stream opens, breaks, reconnects
     * or closes (see StreamStatus). Returns a function that stops it.
     */
    onStatus(fn) {
        if (!this.ibc)
            throw new IbcError('not approved yet');
        return this.ibc.onStatus(fn);
    }
    /** The event stream's state. */
    get streamStatus() {
        return this.ibc?.streamStatus ?? 'closed';
    }
}
