import { type Address, type Envelope, type Hex, type P256Key, type Signer, type Transaction, type Query, type Registration, type Consent, type Grant, type Device, type Publish, type Sources, type Frontier } from './keys.js';
/**
 * The version of the node's API that this client speaks: its HTTP calls and
 * its approval page's messages. A node answers node_info, and its approval
 * page says it is ready, with its apiVersion and its minApiVersion: it serves
 * clients of any version from minApiVersion to apiVersion. The client refuses
 * a node that does not serve its version.
 */
export declare const API_VERSION = 3;
/**
 * The oldest API version that a node built with this client still serves
 * (its approval page uses it). Raise it only when the API changes so that
 * older clients would break; an addition leaves it alone.
 */
export declare const MIN_API_VERSION = 3;
/** Whether a node of apiVersion, serving clients from minApiVersion on, serves this client. */
export declare function servesClient(apiVersion?: unknown, minApiVersion?: unknown): boolean;
export declare class IbcError extends Error {
    name: string;
}
/** Does an error mean the user must approve on the node's page? */
export declare const needsApproval: (err: unknown) => boolean;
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
export declare function topic(value: Address | bigint | number): Hex;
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
    hosts?: {
        agent: Address;
        nodeKey: Address;
        node: string;
    }[];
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
        read: boolean;
        public: boolean;
        deploy: boolean;
        join: boolean;
        leave: boolean;
        functions: string[];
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
    compiler: {
        version: string;
        settings: unknown;
    };
}
/** A call in words, for a page to show while it is signed: "increment 5". */
export declare function describe(what: string, values?: object): string;
/** A function's signature, as grants and consents name it: "pay(address,uint256)". */
export declare function signatureOf(item: AbiItem): string;
/** Whether a function only reads (view or pure). */
export declare const isReadFunction: (item: AbiItem) => boolean;
/** A function of a source, and the contracts that have it. */
export interface SourceFunction {
    item: AbiItem;
    signature: string;
    contracts: string[];
}
/** The functions of a source, by signature: each once, with the contracts that have it. */
export declare function functionsOf(abis: ABIs): SourceFunction[];
/**
 * A function of a source by its signature ("pay(address,uint256)"), or by
 * its name if only one function of the source has that name.
 */
export declare function functionOf(abis: ABIs, nameOrSignature: string): SourceFunction;
/** Where a call goes: at, a contract in the agreement's world; default, the root contract. */
export interface CallOptions {
    at?: Address;
}
/**
 * The constructor's arguments, by name. (Typed as object: every object
 * inherits a `constructor`, so only an own property counts; see ctorOf.)
 */
export type ConstructorArgs = object;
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
export declare class Ibc {
    #private;
    readonly url: string;
    readonly agent: Address;
    root?: Signer;
    appKey?: P256Key;
    /** The node's key, which the agent's registration authorizes. */
    nodeKey: Address;
    /**
     * The newest protocol version the node runs (0: a node from before
     * versions). A deploy names it: the contract runs by those rules.
     */
    protocolVersion: number;
    /**
     * How long the stream may stay silent before the client takes it for broken
     * and reconnects. The node sends a keep-alive every 10 seconds.
     */
    streamTimeoutMs: number;
    /** The first delay before reconnecting; it doubles with each failure, up to 30 seconds. */
    reconnectDelayMs: number;
    /**
     * Connects to a node as an agent.
     * @param url the node, e.g. 'https://node.example'
     */
    static connect(url: string, { agent, root, appKey }: IbcKeys): Promise<Ibc>;
    /** What a node knows of a registered agent: { agent, rootKey, rootScheme, credential }. */
    static agentInfo(url: string, { agent, credential }: {
        agent?: string;
        credential?: string;
    }): Promise<{
        agent: Address;
        rootKey: Hex;
        rootScheme: string;
        credential: Hex;
    }>;
    /**
     * An anonymous read of a public contract: a view or pure function of the
     * agent's copy, if the agent lets anyone read it. No key and no signature;
     * the function runs with msg.sender the zero address.
     */
    static publicRead(url: string, agent: Address, contract: string, method: string, values?: Record<string, unknown>, { at }?: CallOptions): Promise<unknown>;
    constructor(url: string, agent: Address);
    /** One request to /ibc/app. Returns the decoded JSON reply. auth is a signed query for the URL. */
    request(verb: string, action: string, { agent, contract, method, body, auth }?: RequestOptions): Promise<any>;
    /**
     * Signs a transaction with the root key: body is an object, sent as JSON
     * text; label says what it does, for the page to show while signing. The
     * pointers and the source hash come from the node (frontier).
     */
    sign(kind: string, contract: string, body: unknown, label?: string): Promise<SignedTx>;
    /**
     * What goes in the agent's next transaction in contract (none: a deploy):
     * the pointers of the DAG of the agent's transactions, and the contract's
     * source hash. Only the agent may ask: apps never sign transactions.
     */
    frontier(contract?: string): Promise<Frontier>;
    /**
     * Signs a query to the node, with the app key (silently) or else the root.
     * A query is accepted once, within a minute of signing.
     */
    query(action: string, { contract, body, signer }?: {
        contract?: string;
        body?: unknown;
        signer?: Signer;
    }): Promise<SignedQuery>;
    /** The event stream's state. */
    get streamStatus(): StreamStatus;
    /**
     * Calls fn(status, error) whenever the event stream's state changes; error
     * says why it is reconnecting or closed. Returns a function that stops it.
     */
    onStatus(fn: (status: StreamStatus, error?: Error) => void): () => void;
    /**
     * Opens the event stream, and keeps it open: if it breaks, the client opens
     * it again (see StreamStatus). Resolves once it is open; rejects if the node
     * refuses it, or if close() is called first. While the network is down, it
     * waits.
     */
    connect(): Promise<void>;
    /** Calls fn(event) for every event on the stream. Returns a function that stops it. */
    onEvent(fn: (event: IbcEvent) => void): () => void;
    /** Sends a request whose result arrives on the event stream, and waits for that event. */
    submit(verb: string, action: string, options: RequestOptions, timeoutMs?: number): Promise<IbcEvent>;
    /**
     * The registration of this agent on the node: it authorizes the node's key
     * to act for the agent. credential is the root passkey's id, if the root is one.
     */
    registration(credential?: Hex): Registration;
    /** Registers this agent. signature: the root's envelope, if signed already (in a batch). */
    register(registration?: Registration, signature?: Envelope | null): Promise<unknown>;
    /** Is this agent registered on the node? */
    exists(): Promise<boolean>;
    /**
     * Compiles Solidity source on the node: its files, by path, which import
     * each other by those paths (nothing else is fetched). contract names the
     * contract to deploy, "Name" or "path:Name"; it may be left out if the
     * source has only one deployable contract.
     */
    compile(source: Sources, contract?: string): Promise<Compiled>;
    /**
     * ABI-encodes values for one ABI item, on the node: a function's calldata,
     * or a constructor's arguments.
     */
    encode(item: AbiItem, values?: Record<string, unknown>): Promise<Hex>;
    /** The ABIs of a contract's source, as its deploy carries them. */
    abis(contract: string): Promise<ABIs>;
    /** The calldata of a call of method (a name or a signature) of a contract's source. */
    calldata(contract: string, method: string, values?: Record<string, unknown>): Promise<Hex>;
    /** The deploy transaction's body, for a compiled contract; the node encodes the constructor's arguments. */
    deployBody(input: DeployInput): Promise<Record<string, unknown>>;
    /**
     * Deploys a contract and returns its id once it is live. tx: the deploy
     * transaction, if signed already (in a batch); otherwise the root signs it.
     */
    deploy(contract: DeployInput | null, tx?: SignedTx | null): Promise<string>;
    /**
     * A transaction signed by the root key: changes the agreement's state.
     * method is a function of the contract's source, by name or signature; it
     * runs on the root contract, or on the contract at `at`. Resolves with the
     * function's return value; rejects with the revert reason.
     */
    write(contract: string, method: string, values?: Record<string, unknown>, { at }?: CallOptions): Promise<unknown>;
    /**
     * A deploy the node signs silently, if the user lets this app deploy this
     * source: the node compiles it, and encodes the constructor's arguments.
     * Resolves with the contract's id once it is live. public: makes the
     * user's copy public once live, if the user lets this app (otherwise it
     * needs the user); unset, private.
     */
    deploySilently(input: {
        source: Sources;
        contract?: string;
        name?: string;
        constructor?: ConstructorArgs;
        protocol?: string;
        public?: boolean;
    }): Promise<string>;
    /**
     * A join the node signs silently, if the user lets this app join contracts
     * of this source: sourceHash is the hash of the source the app expects the
     * contract to be of (sourceHashOf); the members refuse the join if it is
     * another. Resolves with the join's id; the outcome arrives later, as a
     * join_contract event for it (onEvent). null: the agent has the contract.
     * public: as for deploySilently.
     */
    joinSilently(contract: string, memberUrl: string, memberAgent: Address, { sourceHash, guest, profile, public: isPublic }: {
        sourceHash: Hex;
        guest?: boolean;
        profile?: string;
        public?: boolean;
    }): Promise<string | null>;
    /**
     * A leave the node signs silently, if the user lets this app leave
     * contracts of this source. Resolves with the decision.
     */
    leaveSilently(contract: string): Promise<unknown>;
    /**
     * Makes the agent's copy of a contract public, or private again, if the
     * user lets this app do it for this source. Resolves with the new setting.
     */
    setPublicSilently(contract: string, isPublic: boolean): Promise<boolean>;
    /** A call the node signs silently, if the user allowed this app this function. */
    writeSilently(contract: string, method: string, values?: Record<string, unknown>, { at }?: CallOptions): Promise<unknown>;
    /**
     * A read of a view or pure function, on the root contract or on the
     * contract at `at`: returns its result, at once.
     */
    read(contract: string, method: string, values?: Record<string, unknown>, { at, signer }?: CallOptions & {
        signer?: Signer;
    }): Promise<unknown>;
    /**
     * The events a contract emitted, oldest first: one page of those that
     * pass the filter. To follow new ones, ask again from page.next, or listen
     * to the event stream.
     */
    logs(contract: string, filter?: LogFilter): Promise<LogPage>;
    /** This agent's contracts on the node (an app sees those it may read). */
    contracts(): Promise<ContractSummary[]>;
    /** One of this agent's contracts: its summary ({} if the agent has no such contract). */
    contract(contract: string): Promise<ContractSummary>;
    /** The apps this agent connected, and what each may do. */
    apps(): Promise<AppRecord[]>;
    /** Records a consent the root signed, with the grants it needs (grantsOf), signed with it. */
    registerApp(consent: {
        consent: Consent;
        signature: Envelope;
    }, grants?: {
        grant: Grant;
        signature: Envelope;
    }[]): Promise<boolean>;
    /** Records a device the root signed: a browser of an app (a new one, or another of one approved before). */
    registerDevice(device: {
        device: Device;
        signature: Envelope;
    }): Promise<boolean>;
    /** The message that makes the agent's copy of a contract public (or not), for the root to sign. */
    publishing(contract: string, isPublic: boolean): Publish;
    /**
     * Lets anyone read this agent's copy of a contract (public_read), or stops
     * it. The root signs; signature: its envelope, if signed already (in a batch).
     */
    setPublic(contract: string, isPublic: boolean, signed?: {
        publish: Publish;
        signature: Envelope;
    } | null): Promise<boolean>;
    /** Disconnects an app (by its site), with all its browsers. The root signs. */
    revokeApp(app: string): Promise<boolean>;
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
    join(contract: string, memberUrl: string, memberAgent: Address, { source, guest, profile }: {
        source: Sources;
        guest?: boolean;
        profile?: string;
    }): Promise<string>;
    /** Leaves a contract (no one removes another). Resolves with the decision. */
    leave(contract: string): Promise<unknown>;
    /**
     * Moves the agent's part in a contract to another node, or replaces a
     * compromised node key: node and nodeKey are the new node's URL and key.
     * Send it to the agent's current node, after registering the agent on the
     * new one; the new node then receives the contract's history from the
     * partners and takes over. Resolves with the decision. A guest cannot
     * rotate its key: it leaves and joins again. Only the root key signs it,
     * so IbcApp does not offer it.
     */
    rotateKey(contract: string, node: string, nodeKey: Address): Promise<unknown>;
    /**
     * Tells a contract's partners that the agent's node, the same node with the
     * same key, now answers at node (by default, the URL this client talks to).
     * A partner or a guest sends one for each contract it has a part in, and
     * registers again with the new URL. Resolves with the decision: false if the
     * agent is neither a partner nor a guest of the contract. Only the root key
     * signs it, so IbcApp does not offer it: an app may not move a user's node.
     */
    updateAddress(contract: string, node?: string): Promise<unknown>;
    /** Closes the event stream. */
    close(): void;
}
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
export type ApprovalRequest = {
    type: 'connect';
} | {
    type: 'trust';
    sources: TrustSource[];
} | {
    type: 'deploy';
    source: Sources;
    contract?: string;
    name?: string;
    constructor?: ConstructorArgs;
    protocol?: string;
    public?: boolean;
    exclude?: string[];
} | {
    type: 'permit';
    contract: string;
    public?: boolean;
    exclude?: string[];
} | {
    type: 'call';
    contract: string;
    method: string;
    values?: Record<string, unknown>;
    at?: Address;
} | {
    type: 'leave';
    contract: string;
} | {
    type: 'read';
    contract: string;
    method: string;
    values?: Record<string, unknown>;
    at?: Address;
} | {
    type: 'join';
    contract: string;
    source: Sources;
    contractName?: string;
    memberNode: string;
    memberAgent: Address;
    guest?: boolean;
    public?: boolean;
    exclude?: string[];
};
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
export declare function approve(nodeUrl: string, request: ApprovalRequest & {
    appKey: Hex;
    appName?: string;
}): Promise<ApprovalResult>;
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
export declare class IbcApp {
    #private;
    readonly node: string;
    /** The app's name, which the node's page shows the user next to the app's site. */
    readonly name: string;
    /** The client the app uses once the user approved it; null before. */
    ibc: Ibc | null;
    /**
     * Opens the app's connection to the user's node, making the app's key the
     * first time. name is the app's name (at most 64 characters): the node's
     * page shows it to the user, with the app's site, when it asks them.
     */
    static open(nodeUrl: string, { name }?: {
        name?: string;
    }): Promise<IbcApp>;
    private constructor();
    /** The agent the app acts for, once the user approved it; null before. */
    get agent(): Address | null;
    /**
     * Asks the user who they are: the node's page signs the user in (or creates
     * their identity), and connects this app, with no permissions. Resolves
     * with the user's agent id. Other requests connect the app too; this one
     * only asks for that.
     */
    connect(): Promise<Address>;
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
    trust(sources: TrustSource[]): Promise<ApprovalResult>;
    /**
     * Deploys a contract from Solidity source: silently if the user trusts the
     * app with this source, and otherwise on the node's page, where the user
     * approves the deploy and the app's permissions for the source (public and
     * exclude, as for trust). The user's node compiles it. Resolves with the
     * contract's id.
     */
    deploy(input: {
        source: Sources;
        contract?: string;
        name?: string;
        constructor?: ConstructorArgs;
        protocol?: string;
        public?: boolean;
        exclude?: string[];
    }): Promise<string>;
    /**
     * Asks the user for permissions on an existing contract (one the agent
     * joined); with { public }, proposes to let anyone read it, or to stop it;
     * exclude, as for trust.
     */
    permit(contract: string, options?: {
        public?: boolean;
        exclude?: string[];
    }): Promise<ApprovalResult>;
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
    join(contract: string, memberNode: string, memberAgent: Address, { source, contractName, guest, public: isPublic, exclude }: {
        source: Sources;
        contractName?: string;
        guest?: boolean;
        public?: boolean;
        exclude?: string[];
    }): Promise<string>;
    /**
     * Leaves a contract: silently if the user trusts the app with this
     * source, and otherwise on the node's page. Resolves with the decision.
     */
    leave(contract: string): Promise<unknown>;
    /**
     * Makes the user's copy of a contract public, or private again: silently
     * if the user trusts the app with this, and otherwise on the node's page.
     * Resolves with the new setting.
     */
    setPublic(contract: string, isPublic: boolean): Promise<boolean>;
    /**
     * Reads silently if the user allowed it, and otherwise asks the user. at:
     * a contract in the agreement's world (default: the root contract).
     */
    read(contract: string, method: string, values?: Record<string, unknown>, { at }?: CallOptions): Promise<unknown>;
    /**
     * The events a contract emitted (see Ibc.logs), for a contract the app has
     * a permission for.
     */
    logs(contract: string, filter?: LogFilter): Promise<LogPage>;
    /**
     * Writes silently if the user allowed this function, and otherwise asks
     * the user. at: a contract in the agreement's world (default: the root
     * contract).
     */
    write(contract: string, method: string, values?: Record<string, unknown>, { at }?: CallOptions): Promise<unknown>;
    /**
     * Calls fn(event) for every event of the contracts the app may read, and
     * opens the event stream, which then stays open (it reconnects by itself).
     * Returns a function that stops it.
     */
    onEvent(fn: (event: IbcEvent) => void): () => void;
    /**
     * Calls fn(status, error) whenever the event stream opens, breaks, reconnects
     * or closes (see StreamStatus). Returns a function that stops it.
     */
    onStatus(fn: (status: StreamStatus, error?: Error) => void): () => void;
    /** The event stream's state. */
    get streamStatus(): StreamStatus;
}
export {};
