/** A hex string, with 0x. */
export type Hex = string;
/** An agent id or node key: a checksummed address. */
export type Address = string;
export declare const DOMAIN: {
    readonly name: "ibc";
    readonly version: "1";
};
export declare const TYPES: {
    readonly Transaction: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "kind";
        readonly type: "string";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }, {
        readonly name: "agentPointers";
        readonly type: "bytes32[]";
    }, {
        readonly name: "contractPointers";
        readonly type: "bytes32[]";
    }, {
        readonly name: "contract";
        readonly type: "Contract";
    }];
    readonly Registration: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "node";
        readonly type: "string";
    }, {
        readonly name: "nodeKey";
        readonly type: "address";
    }, {
        readonly name: "credential";
        readonly type: "bytes";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
    readonly Query: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "action";
        readonly type: "string";
    }, {
        readonly name: "target";
        readonly type: "string";
    }, {
        readonly name: "contract";
        readonly type: "string";
    }, {
        readonly name: "body";
        readonly type: "string";
    }, {
        readonly name: "time";
        readonly type: "uint64";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
    readonly Grant: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "nodeKey";
        readonly type: "address";
    }, {
        readonly name: "sourceHash";
        readonly type: "bytes32";
    }, {
        readonly name: "kind";
        readonly type: "string";
    }, {
        readonly name: "function";
        readonly type: "string";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
    readonly Consent: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "app";
        readonly type: "string";
    }, {
        readonly name: "appKey";
        readonly type: "bytes";
    }, {
        readonly name: "sourceHash";
        readonly type: "bytes32";
    }, {
        readonly name: "read";
        readonly type: "bool";
    }, {
        readonly name: "public";
        readonly type: "bool";
    }, {
        readonly name: "deploy";
        readonly type: "bool";
    }, {
        readonly name: "join";
        readonly type: "bool";
    }, {
        readonly name: "leave";
        readonly type: "bool";
    }, {
        readonly name: "functions";
        readonly type: "string[]";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
    readonly Device: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "app";
        readonly type: "string";
    }, {
        readonly name: "appKey";
        readonly type: "bytes";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
    readonly Publish: readonly [{
        readonly name: "agent";
        readonly type: "address";
    }, {
        readonly name: "contract";
        readonly type: "string";
    }, {
        readonly name: "public";
        readonly type: "bool";
    }, {
        readonly name: "time";
        readonly type: "uint64";
    }, {
        readonly name: "nonce";
        readonly type: "string";
    }];
};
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
    contract: string;
    kind: string;
    agent: Address;
    nonce: string;
    body: string;
    agentPointers: Hex[];
    contractPointers: Hex[];
    /** The contract's type: the hash of its source (sourceHashOf). */
    sourceHash: Hex;
    /** A call's function selector, as its data starts (0x and 8 hex digits); empty for the other kinds. */
    selector: string;
    salts: {
        contract: Hex;
        method: Hex;
        data: Hex;
    };
}
/** What the node gives for an agent's next transaction in a contract (get_frontier). */
export interface Frontier {
    agentPointers: Hex[];
    contractPointers: Hex[];
    sourceHash?: Hex;
}
export interface Registration {
    agent: Address;
    node: string;
    nodeKey: Address;
    credential: Hex;
    nonce: string;
}
export interface Query {
    agent: Address;
    action: string;
    target: string;
    contract: string;
    body: string;
    time: number;
    nonce: string;
}
/**
 * Lets the agent's node sign one kind of transaction silently, for contracts
 * of one source: a call of one function (by signature), a deploy, a join, or
 * a leave.
 */
export interface Grant {
    agent: Address;
    nodeKey: Address;
    sourceHash: Hex;
    kind: 'call' | 'deploy' | 'join' | 'leave';
    /** For a call: the function's signature, "pay(address,uint256)"; otherwise empty. */
    function: string;
    nonce: string;
}
/** What the agent lets an app do, for contracts of one source; it stays on the agent's node. */
export interface Consent {
    agent: Address;
    app: string;
    appKey: Hex;
    sourceHash: Hex;
    /** Read without asking. */
    read: boolean;
    /** Make the agent's copies of the source's contracts public (public_read), or private, without asking. */
    public: boolean;
    /** Have the node deploy the source, join contracts of it, and leave them, without asking. */
    deploy: boolean;
    join: boolean;
    leave: boolean;
    /** Have the node call these functions without asking, by signature. */
    functions: string[];
    nonce: string;
}
export interface Device {
    agent: Address;
    app: string;
    appKey: Hex;
    nonce: string;
}
/** Lets anyone read the agent's copy of a contract (public_read), or stops it. */
export interface Publish {
    agent: Address;
    contract: string;
    public: boolean;
    /** Unix milliseconds: the node takes only a newer choice than it has. */
    time: number;
    nonce: string;
}
/** The message of each type. */
export interface Messages {
    Transaction: Transaction;
    Registration: Registration;
    Query: Query;
    Grant: Grant;
    Consent: Consent;
    Device: Device;
    Publish: Publish;
}
/** One message to sign, with its type. */
export type Item = {
    [T in MessageType]: {
        type: T;
        message: Messages[T];
        label?: string;
    };
}[MessageType];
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
export type About = Item | {
    type: 'Batch';
    messages: Item[];
};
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
export declare const ZERO_ADDRESS: Address;
export declare function toHex(bytes: Uint8Array): Hex;
export declare function fromHex(hex: Hex): Uint8Array;
export declare const keccak256: (bytes: Uint8Array) => Uint8Array;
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
export declare function sourceHashOf(source: Sources): Hex;
/** A function signature's selector ("pay(address,uint256)" -> 4 bytes, hex): how calldata starts. */
export declare const selectorOf: (signature: string) => Hex;
/** A random salt: 32 bytes, hex. */
export declare function salt(): Hex;
/**
 * A transaction of the agent, with its layers filled: the frontier's
 * pointers, the source hash (a deploy's and a join's from the body, the
 * others' from the frontier), a call's selector, random salts and nonce.
 * body is the JSON text of the kind's body.
 */
export declare function newTransaction({ contract, kind, agent, body }: {
    contract: string;
    kind: string;
    agent: Address;
    body: string;
}, frontier: Frontier): Transaction;
/** A random nonce, as hex without 0x. */
export declare function nonce(): string;
/** The time in unix seconds, for queries. */
export declare const now: () => number;
/** An address in its checksummed form (EIP-55). */
export declare function checksum(address: string): Address;
/**
 * The agent address of a public key (65 bytes, uncompressed): the last 20
 * bytes of the keccak256 of its coordinates, for P-256 and secp256k1 keys.
 */
export declare function addressOf(publicKey: Uint8Array): Address;
/** The EIP-712 digest of a message of one of TYPES. A transaction's is its id. */
export declare function digestOf<T extends MessageType>(type: T, message: Messages[T]): Uint8Array;
/** The root of the tree that leaf and its proof are in. */
export declare function merkleRoot(leaf: Uint8Array, proof: Hex[]): Uint8Array;
/** The root of the tree of leaves, in order, and each leaf's proof. */
export declare function merkleTree(leaves: Uint8Array[]): {
    root: Uint8Array;
    proofs: Hex[][];
};
/** A P-256 key made with WebCrypto (an app's key); the private key cannot be extracted. */
export declare function newP256Key(): Promise<P256Key>;
/** A signer for a WebCrypto P-256 key: ECDSA with SHA-256 over the digest. */
export declare function p256Signer({ privateKey, publicKey }: P256Key): Signer;
/** A passkey: its credential id, and its public key (65 bytes, uncompressed). */
export interface Passkey {
    credentialId: Hex;
    publicKey: Uint8Array;
}
/**
 * Makes a passkey on this site (rpId: its domain). Returns its credential id
 * and public key. The phone, computer or security key asks the user.
 */
export declare function createPasskey({ rpId, userName, displayName }: {
    rpId?: string;
    userName: string;
    displayName?: string;
}): Promise<Passkey>;
/** Asks the user to choose one of this site's passkeys; returns its credential id. */
export declare function choosePasskey({ rpId }?: {
    rpId?: string;
}): Promise<Hex>;
/** A signer for a passkey: the digest is the WebAuthn challenge. */
export declare function passkeySigner({ credentialId, publicKey, rpId }: Passkey & {
    rpId?: string;
}): Signer;
/** Signs a message of one of TYPES. Returns its digest and envelope. */
export declare function sign<T extends MessageType>(signer: Signer, type: T, message: Messages[T], label?: string): Promise<{
    digest: Uint8Array;
    envelope: Envelope;
}>;
/**
 * Signs several messages with one signature, over the root of their Merkle
 * tree: one envelope for each, in order, with its proof. With a passkey, the
 * user approves once.
 */
export declare function signBatch(signer: Signer, items: Item[]): Promise<Envelope[]>;
/**
 * The grants a consent needs for the agent's node: one for each function it
 * names, one for deploys and one for joins if it allows them.
 */
export declare function grantsOf(consent: Consent, nodeKey: Address): Grant[];
