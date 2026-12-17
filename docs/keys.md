# Identity and keys

How an agent is identified, who signs what, and how apps act for a user. The API reference has the
[wire formats](api.md#signatures); this page is the design.

- [1. Two keys](#1-two-keys)
- [2. Addresses](#2-addresses)
- [3. What partners check](#3-what-partners-check)
- [4. Apps, permissions and grants](#4-apps-permissions-and-grants)
- [5. Deploying and joining: users sign the source](#5-deploying-and-joining-users-sign-the-source)
- [6. The signature envelope](#6-the-signature-envelope)
- [7. Passkeys in the web interface](#7-passkeys-in-the-web-interface)
- [8. The approval page](#8-the-approval-page)
- [9. Keys on the command line](#9-keys-on-the-command-line)
- [10. What to know](#10-what-to-know)
- [11. The DAG of transactions](#11-the-dag-of-transactions)

## 1. Two keys

An agent has two keys:

| Key | Where | Signs |
|---|---|---|
| **Root key** | The user's device: a passkey, made on the node's web page (or a key file, from the command line) | Everything the user approves: the registration, deploys, joins, leaves, every transaction the user approves, the user's permissions for apps, and which of the user's contracts are public |
| **Node key** | The user's node (one key per node, shared by the agents it serves) | Consensus blocks; and the calls, deploys, joins and leaves the user lets apps make silently, under the user's **grants** |

The node never holds the root key. The root key is the agent's identity: its address is the agent id
and `msg.sender` in contracts.

## 2. Addresses

An agent's address is the last 20 bytes of the keccak256 of its root public key's coordinates:
Ethereum's formula, applied to P-256 keys (passkeys) and secp256k1 keys (key files) alike.

## 3. What partners check

A transaction reaches partners in one of two forms, and they accept nothing else:

- **Signed by the root key.** Any kind of transaction. The signature proves the user approved it.
- **Signed by the agent's node, under a grant.** Each grant lets the node sign one thing, for
  contracts of one source: calls to one function, deploys, joins, or leaves. The grant is signed by the
  agent's root key and names:

  | Field | Meaning |
  |---|---|
  | `agent` | The agent |
  | `nodeKey` | The node that may sign |
  | `sourceHash` | The contracts it is for: the hash of their Solidity source, all its files ([source hash](api.md#transactions)) |
  | `kind` | `call`, `deploy`, `join` or `leave` |
  | `function` | For a call: the function, by signature: `post(string)` |
  | `nonce` | Random, so two grants of the same permission are different |

  Every partner checks the grant's signature (`identity.Verify`), that the node signed, and that the
  transaction is what the grant allows: a call whose calldata starts with the function's selector; a
  deploy of the grant's source, naming the grant's node; a join that names the grant's source and
  node; a leave. In execution, a call's or a leave's contract must be of the grant's source, and the
  node still the agent's node in this contract, so a grant stops working when the agent moves to
  another node. A join of another source than the contract's is refused, as any join is. A leave
  is the agent's own: no one removes another.

  The root usually signs many grants at once, with one signature over a Merkle tree of them
  ([section 6](#6-the-signature-envelope)). A partner receives only the grant for the transaction in
  front of it, and the hashes on its path: nothing of the user's other grants.

Partners also check every transaction's place in the
[DAG of transactions](#11-the-dag-of-transactions): its source hash is the contract's, and its
pointers fit the contract.

Execution also checks that the agent is a partner or a [guest](consensus.md#11-guests) of the
contract. A guest's node is recorded when the guest joins, so a guest's grant works the same way:
its node signs, and the hosts' nodes only pass the transaction on.

Partners cannot tell whether the user watched each silent transaction; they can tell that the user
allowed this function (or deploys, joins, or leaves), for this source, to this node. A node, even a corrupt
one, can sign nothing else in the user's name. Apps never sign anything partners accept: they only
ask the user's node, which the user trusts with everything they have.

## 4. Apps, permissions and grants

An app on any site acts for the user through the user's node, never with the user's keys:

- **The app's key.** The app makes a key in the browser, which cannot be extracted, and keeps it.
  The node learns it when the user first approves the app. It identifies the app to the node; it
  signs nothing that reaches partners.
- **Connecting.** An app learns who the user is by sending the user to the node's approval page
  with a `connect` request. The page knows the user from this browser, or the user signs in with
  the passkey, or creates an identity there. The root signs a `Device` message ("connect
  wishes.example.com"), and the node records the app with this browser's key and no permissions.
  The app learns the agent id. The app's first other request does the same if it skipped this.
- **Apps are known by their site.** The node keeps permissions per app site (its origin, which the
  browser vouches for), and each browser's key as one of the app's **devices**. When the user uses
  the app on another computer, its first request that needs the node connects that browser: the
  root signs a `Device` message ("connect wishes.example.com") in the same approval,
  and the app's permissions apply to it. Nothing to choose again.
- **Trusting an app, once.** An app lists the contract sources it uses (`trust`), and the user
  approves it on the node's page with one click and one passkey prompt. For each source, by
  default, the app may, without asking: read; call every function; deploy the source; join its
  contracts and leave them. The app may ask for
  **exceptions**: functions the node should ask the user about each time, such as payments or votes.
  It may also ask to make the user's copies **public**, or private again (a profile must be public,
  so others see the user's name); off unless it asks. The page shows this in a few lines, with every
  detail under "More details" for the user who wants to review or change it.
- **Permissions, per contract source.** What the user approves for a source is a **consent**, kept
  by the node: read, public, deploy, join, leave, and the functions to call. The root key signs it
  with the **grants** partners need: one per function, one each for deploys, joins and leaves
  (making a copy public stays on the node, so it needs none); all, for every source,
  with one signature. All name the contract's **source hash**, the keccak256 of its Solidity source:
  the user grants for what they could read. The node keeps them, per app and per source.
- **A source the app did not list.** Its first deploy or join, or `permit` for an existing contract,
  opens the approval page, which asks for that action and the app's permissions for the source in
  one approval, with the same defaults. The user can change an app's permissions later on a
  contract's page on the node (a new consent, with its grants).
- **Silent reads:** the app signs its request with its key; the node answers if allowed.
- **Silent calls, deploys, joins and leaves:** the app asks the node; if allowed, the node signs
  the transaction with its own key, under the grant for it, and sends it to consensus. To deploy,
  the app sends the source and the node compiles it. To join, the app names only the hash of the
  source it expects; the members refuse the join if the contract is of another source.
- **Silent public and private:** if allowed, the node makes the user's copy public, or private
  again, at the app's request.
- **Everything else** (excluded functions, reads when not allowed, sources not trusted, moving to
  another node, disconnecting an app): the app sends the user to the node's
  [approval page](#8-the-approval-page), where the root key signs.
- **Disconnecting** an app (on the node's page, with the root key) makes the node forget all its
  browsers and permissions at once.

Only the agent itself reads its copy of a contract: queries are signed by the root key or by an app
the agent connected, and contracts see the agent as `msg.sender`. The one exception is the agent's
own choice: a **public** contract.

**Public contracts.** The user may let anyone read their copy of a contract, to publish information.
The root signs a `Publish` message (for one contract, kept by the node; partners never see it), and
then the node answers unsigned reads of that copy ([`public_read`](api.md#public-contracts)). Such a
read acts for no one: only `view` and `pure` functions run, with `msg.sender` the zero address, so
the contract decides what an unknown reader sees, and can refuse with
`require(msg.sender != address(0))`. It is off unless the user turns it on: at a deploy or a join
(an app may propose it, ticking the box on the approval page), or on the contract's page; or an app
the user lets do it turns it on, without asking. Each
partner decides for their own copy; one partner can publish what all partners share, as any partner
could already show it.

## 5. Deploying and joining: users sign the source

Apps send Solidity **source**, not bytecode: the contract's files, by path, which import each
other by those paths and are all the compiler gets. The user's node compiles it (with the compiler version
this release of ibc pins, and fixed settings), shows it to the user on request, and packages the
deploy transaction: the root contract's bytecode and constructor arguments, the ABIs of the
source's contracts, the membership functions, the source, and the compiler's version and settings.
The user signs that with the root key. An app cannot slip in code the user was not shown.

A **call** is calldata: the user's node shows the function and its values, from the source's ABIs,
and the user signs the encoded call. In a source, a selector means one function (the node refuses a
source where it does not), so what the page shows is what partners run.

A user who **joins** reads the source too, every file of it, and signs the join, which names the
source's hash (over all the files and their paths), with
the app's permissions and the public choice, in one approval. The members refuse a join for another
source. Once the members accept it, the joiner's node compiles the deploy's source with the deploy's
compiler, downloading that version if it does not have it, and compares it with the deploy's code,
ABIs and membership functions: if they differ, it does not join. If it cannot get that compiler, it joins and warns the user: the
contract is marked "source not checked" on the node's page, and its summary has
`source_check: "unchecked"` with the reason ([API](api.md#join_contract)).

## 6. The signature envelope

Every message is signed as its [EIP-712](https://eips.ethereum.org/EIPS/eip-712) digest (domain
`{name: "ibc", version: "1"}`); a transaction's id is that digest. The envelope:

| Field | Meaning |
|---|---|
| `scheme` | `secp256k1-eip712` (key files, node keys), `p256` (app keys), `webauthn` (passkeys) |
| `key` | The signing public key, uncompressed (optional for secp256k1) |
| `sig` | The signature |
| `authenticatorData`, `clientDataJSON` | WebAuthn only |
| `certificate` | A node's grant: `{grant, signature}`, the root's signature. Only for node-signed transactions |
| `proof` | For one signature over several messages: this message's Merkle proof |

**One signature, many messages.** One root signature can cover several messages: it signs the root
of a Merkle tree whose leaves are their EIP-712 digests, and each message's envelope carries its
proof, the hashes on its path ([format](api.md#the-envelope)). The approval page uses it so that
one approval covers, for example, an app's consents and all their grants, and the deploy. Each
message can then be shown alone: a partner checking a grant gets that grant and its proof, nothing
else. A message signed alone has no proof: the key signed its digest.

Inside consensus, no check uses a clock: every partner reaches the same answer from the block alone.

## 7. Passkeys in the web interface

The root passkey belongs to the node's address: the phone lets only that site use it. The node is the
user's representation on the internet.

- **Create an identity:** two approvals. The page makes the root passkey, then the root signs the
  registration and the permission for this page's own key, in one batch.
- **The page's key.** The node's own page is an app with permission to read every contract of the
  agent. It reads silently; every transaction it makes asks for the root passkey.
- **Sign in on a new device:** the passkey is synced there (iCloud Keychain, Google Password
  Manager) or on a phone nearby. The user chooses it; the page finds the agent by the passkey's
  credential id (`agent_info`), and the root approves a key for this browser's page. Two approvals.
- **Sign out** forgets the identity in this browser; the passkey stays on the user's devices.

Passkeys need a secure page: `https`, or `http://localhost`. They do not work at an IP address.

## 8. The approval page

An app opens `/approve.html` on the user's node in a new window (on a click), and exchanges messages
with it:

1. The page sends `{type: "ibc-ready", apiVersion: 3, minApiVersion: 3}`: it accepts apps that speak
   any version from `minApiVersion` to `apiVersion`, and an app refuses a page that does not.
2. The app sends a request with the API version it speaks (`apiVersion`, within that range), its
   key (`appKey`), and optionally its name (`appName`, at most 64 characters). The page shows the
   name next to the app's site: the app claims the name, the browser vouches for the site.

   | `type` | Fields | The user approves |
   |---|---|---|
   | `connect` | none | Connecting the app: it learns the agent id, with no permissions |
   | `trust` | `sources`: a list of `{source, contract, public, exclude}` | Trusting the app with these sources: for each, its permissions, with the defaults above; `exclude` lists functions (by name or signature) to ask about each time. The user may leave a source out; creating, joining and leaving are chosen once for all the sources included. One approval |
   | `deploy` | `source` (files by path), `contract` (`Name` or `path:Name`, optional), `name`, `constructor`, `protocol`, `public`, `exclude` | The deploy, compiled by the node; and the app's permissions for this source, the first time |
   | `permit` | `contract`, `public`, `exclude` | The app's permissions for an existing contract's source |
   | `call` | `contract`, `method` (a function of the source, by name or signature), `values`, `at` (optional: the contract's address in the agreement; default the root contract) | A transaction, signed by the root: the page shows the function and its values, encodes the call, and signs the calldata |
   | `leave` | `contract` | Leaving the contract, signed by the root |
   | `read` | `contract`, `method`, `values`, `at` | A read, signed by the root |
   | `join` | `contract`, `source` (files by path), `contractName` (optional, as for a deploy), `memberNode`, `memberAgent`, `guest`, `public`, `exclude` | Joining a contract, of the source shown; and the app's permissions for this source, the first time. The page answers `{request, sourceHash}` (the join's id, and its source hash) once the join is sent, and closes: the outcome reaches the app as a `join_contract` event for that id |

   `public` (optional, `true` or `false`) is what the app proposes for "Anyone may read this
   contract": the box on the page starts ticked or not, and the user decides. In the app's
   permissions for the source (and in a trust), it proposes letting the app change that later. Without it, the box
   starts off for a deploy or a join, and as it is for a permit. The root signs the `Publish` in the
   same approval. A guest has no copy, so a guest's join shows no box.

3. The page answers `{type: "ibc-done", result}` (with the agent's id) or `{type: "ibc-denied",
   reason}`.

If this browser has no identity on the node, the page first offers to sign in with the passkey, or
to create an identity (a passkey, and the registration: two approvals). If the browser has an identity the node no longer
knows (its data was reset, or the node's own site was disconnected), the page offers to register
again (one approval), and then shows the request. The node's main page does the same.

**The page's design: one decision, the details folded away.** The page shows the app's site (its
origin, which the browser vouches for) and the request as a question, in large type ("Do you trust
the application Wishes on https://wishes.example.com?"), with a line saying what it means ("The app
asks for your permission to modify your personal digital agent on your behalf"), and two large
buttons: approve (or **Trust**) and **Not now**. For a trust, under the question, only a count:
"The app asks your permission for 6 actions over 1 contract" (each permission is an action: create,
join and leave, once for all; reading, each function and public, in each included contract), kept
up to date as the user changes the details. Everything else is under **More details**, contract
names included:
first what the app may do with every contract the user lets it use (create new ones, join them,
leave them), then for each source a folded block, with a checkbox to include it or leave it out,
whose title sums up the choices, and inside, reading the user's copies, writing (every function,
which the node signs), making the copies public, and the code behind a link. A source left out
gets no consent: the app can neither create nor join its contracts silently. Leaving every source
out makes everything manual: the approval only connects the app, as `connect` does, and it asks
the user each time. The node still signs
each source's creates, joins and leaves under its own consent: the global choices are copied into
each included source's consent, so that a grant never covers a source the user did not see. Most people approve without opening it; the
few who check can review and change everything, and warn others. It is built for a phone first.
If the request comes from a new browser of an app the user approved before, the approval also
connects that browser (a `Device` message in the same signature). `IbcApp`, in the client package
[`@ouripoupko/ibc`](../js), does all of this for an app: it tries silently first, and opens the page
when the node says the user must approve.

## 9. Keys on the command line

```sh
ibc key new alice.key                                 # a root key (secp256k1); prints the agent id
ibc sign registration -key alice.key -node URL -node-key 0x57E3…
ibc sign tx -key alice.key -kind call -contract ID -body '{"data": "0xd09de08a"}' \
  -frontier "$FRONTIER"                                # calldata: increment(); FRONTIER: get_frontier's reply
ibc sign query -key alice.key -action get_contracts
ibc sign publish -key alice.key -contract ID -public=true   # let anyone read your copy (set_public)
```

The root key file signs everything; `ibc.sh` uses it.

## 10. What to know

- **The root passkey belongs to the node's address.** If the node moves, the root cannot be used at
  the new address. A native app for the root key will lift this.
- **Losing every device that holds the root** loses the identity; recovery through trusted friends is
  future work.
- **The node is trusted with the silent transactions you allow,** and only those: partners refuse
  anything else it signs. Apps are not trusted: they only ask your node.
- **Revoking a grant on other nodes** is not needed: only your node can use it, and your node forgets
  it when you disconnect the app. A grant ends for everyone when you move to another node.
- **The node's operator** can read everything stored on the node.

## 11. The DAG of transactions

An agent's history is its transactions, in all its contracts. Every transaction links back into it,
so that the agent has one history it can prove (the personal ledger of the ssDA paper):

- **Agent pointers:** the ids of the agent's finalized transactions, in any contract, that none of
  its finalized transactions points to yet: the agent's *frontier*.
- **Contract pointers:** the ids of the contract's finalized transactions that no finalized
  transaction points to yet: the contract's frontier.

A transaction points to every transaction of its frontiers, so the DAG has no branch left out: when
transactions were signed at the same time, the next one points to all of them. The pointers name
only finalized transactions, so a transaction never waits for another, and never points to one that
may not happen. They may be stale: a transaction signed before the newest ones were finalized points
to older ones, and that is valid.

A transaction's id is also **layered**, so that the agent can later show it down to one layer and
keep the rest hidden:

| Layer | Holds | Shows |
|---|---|---|
| Transaction (outer) | agent, kind, nonce, pointers, and the hash of the contract layer | that the agent acted, when in its history, and what kind of act |
| Contract | a salt, the contract's source hash (its type), the contract id, and the hash of the method layer | in which contract, of which type |
| Method | a salt, the selector of a call's function, and the hash of the data layer | which function |
| Data | a salt, and the body | the arguments |

Each layer is an EIP-712 struct inside the one above, which holds only its hash. The salts keep a
hidden layer from being guessed: there are few function selectors and few contract types. The
agent's signature covers the outer layer, and so every layer under it.

**Who fills it in.** The agent's node keeps both frontiers, and gives them to whoever signs
([`get_frontier`](api.md#get_frontier)); it fills them in itself in what it signs under a grant.
The node takes the agent's frontier from the transactions consensus finalizes. For a contract the
agent is a guest of, it takes them when a host reports them.

**What is checked.** The node checks, before ordering a transaction, what its layers repeat of its
body: a call's selector, and a deploy's or a join's source hash. Partners check the rest against the
contract, the same way, from the ordered transactions alone: the source hash is the contract's; every
contract pointer is a transaction of the contract; no agent pointer is another agent's transaction of
the contract. A pointer into another contract cannot be checked here. A transaction that fails is
recorded and changes nothing, and a membership change that fails is refused.

**What it does not do yet.** No tool shows a history to someone else, or checks what is shown:
the format is laid down first, so that histories have it from the start. Also:

- An agent's node is trusted with its frontier. A corrupt node can leave out a transaction from the
  agent's pointers; it is caught only when someone compares two of the agent's histories.
- A joining agent and a guest have no copy of the contract, so their transactions there have no
  contract pointers.
- The agent's frontier is on its node. An agent that moves to another node starts there with an
  empty frontier.

