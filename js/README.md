# @ouripoupko/ibc

The JavaScript client of [ibc](https://github.com/ouripoupko/ibc-go) nodes, for apps and tools.
It works in browsers and in Node.js 20 and later, from JavaScript or TypeScript (types included),
and has no dependencies.

```sh
npm install @ouripoupko/ibc
```

On ibc, every user has their own node, and signs with a passkey that only their node's site can use.
An app never holds the user's keys. It has a key of its own, kept in the browser, and works through
the user's node:

- **The user approves on their node.** When the app needs the user, it opens the node's approval
  page in a popup, where the user signs in (or creates an identity) and approves with their passkey.
- **The user decides what the app may do without asking:** read, and have the node call some
  functions, per contract source. Everything else, the app asks each time.

## An app: `IbcApp`

```js
import { IbcApp } from '@ouripoupko/ibc';

const app = await IbcApp.open('https://node.example', { name: 'Chat' });   // the user's node, and the app's name
// app.agent: the user's agent id, once the user approved the app; null before.

// A source is the contract's files, by path; they import each other by these paths.
const source = { 'Chat.sol': await (await fetch('/Chat.sol')).text() };

// From a click (browsers open the approval page only from a click): the user trusts the app, once.
// Everything is allowed without asking, but the functions the app excludes.
await app.trust([{ source, exclude: ['setTopic'] }]);
// app.agent: now the user's agent id.

const chat = await app.deploy({ source, constructor: { initialTopic: 'lunch' } });   // silent
await app.write(chat, 'post', { text: 'hi' });             // silent
await app.read(chat, 'topic');                             // silent
await app.write(chat, 'setTopic', { newTopic: 'dinner' }); // excluded: opens the node, the user approves
app.onEvent((event) => console.log(event));                 // events of the app's contracts
```

`trust` takes a list of sources, each `{ source, contract, public, exclude }`: `contract` names the
contract if the source has several; `public: true` asks to also make the user's copies of its
contracts public, or private again (a profile, for example); `exclude` lists functions, by name or signature, that the node
should ask the user about each time (payments, votes). The user sees it as one question, with the
details folded away, and approves it with one passkey prompt. In the details the user may leave a
source out, or keep the app from creating, joining or leaving contracts at all; the result's
`sources` lists the sources the user included (none if the user made everything manual: then the app is only connected, and asks each time). `IbcApp.open`'s `name` is the app's name, which the
page shows with the app's site ("Do you trust the application Chat on https://chat.example?").
`app.connect()` only asks who the user is, with no permissions.

`deploy`, `join`, `leave`, `setPublic`, `read` and `write` try silently first, and open the approval page when the node
says the user must approve: for a source the user did not trust the app with, the page asks for
that action and the app's permissions for the source at once (with `public` and `exclude`, as for
`trust`). They resolve with the function's result, and reject with an `IbcError` when the
contract failed the call: a revert (`execution reverted: …`), an argument the function does not take
or lacks, a value of the wrong type, an unknown function. Also: `app.permit(contract)` asks for permissions on an existing contract, and
`app.join(contract, memberNode, memberAgent, { source, guest, contractName })` asks the user to join one, as a
partner or as a guest (`contractName`, `Name` or `path:Name`, if the source has several contracts).
`app.leave(contract)` leaves a contract, and resolves with the decision (no one removes another).

## Joining

The app passes the contract's source to `join`. If the user trusts the app with this source, the
node joins silently, naming only the source's hash. Otherwise the user reads the source on their
node, and approves the join, the app's permissions and the public choice at once. Either way the
join names the source's hash: the members refuse it if it is not the contract's. The approval window closes as soon as the join is
sent, and `join` resolves with its id; the outcome arrives later, as an event:

```js
const source = { 'Chat.sol': await (await fetch('/Chat.sol')).text() };  // the deployed files, same paths
const id = await app.join(chat, memberNode, memberAgent, { source });
app.onEvent((event) => {
  if (event.action !== 'join_contract' || event.request !== id) return;
  // event.reply: true once the user's node holds the contract.
  // event.source_check: 'verified' (the source compiles to the deployed code), 'unchecked' (the
  // node could not compile it: event.reason says why), or 'mismatch' (it did not join).
});
```

Open the event stream (`onEvent`) before the join, or read the contract again after: events sent
while the stream is closed are lost. `Ibc.join` (for tools) works the same, with `{ source }`.

## Public contracts

A user may let anyone read their copy of a contract, unsigned: its `view` and `pure` functions run
with `msg.sender` the zero address, so the contract decides what an unknown reader sees. The app
proposes it, and the user decides on the approval page. If the user's trust for the source lets
the app (it asked with `public: true`), it does so silently; otherwise the approval page asks:

```js
const board = await app.deploy({ source, public: true });   // public once live
await app.join(contract, memberNode, memberAgent, { source, public: true });
await app.setPublic(contract, false);                       // private again

// Anyone, with no key, in any page or in Node.js:
import { Ibc } from '@ouripoupko/ibc';
await Ibc.publicRead('https://node.example', agent, contract, 'topic');
```

The user's own client has `ibc.setPublic(contract, true | false)`, signed by the root.

## The event stream

Events (the outcomes of transactions) arrive on a stream from the node. `onEvent` opens it, and it
stays open: if it breaks (the network, the node restarting) or goes silent for 30 seconds, the client
opens it again, waiting longer after each failure, up to 30 seconds. `onStatus` tells the app:

```js
app.onStatus((status, error) => {
  // 'connecting' | 'open' | 'reconnecting' | 'closed'; error says why it is not open
  showOnline(status === 'open');
  if (status === 'open') refresh();      // events sent while it was down are lost: read again
});
app.streamStatus;                        // the current state
```

It stops, with `closed`, only after `close()`, when the node refuses the stream (for example an app
the user disconnected), or when reopening it would need the user's passkey (a client whose only key
is a passkey): then `connect()` opens it again, from a click. `connect()` resolves when the stream is
open, and waits while the node is unreachable. `Ibc` has the same `onStatus`, `streamStatus`,
`connect()` and `close()`; `streamTimeoutMs` and `reconnectDelayMs` tune it.

An event of a transaction that succeeded carries the logs the contract emitted (`event.logs`),
decoded with the source's ABIs: `{ event: 'Transfer', args: { from, to, amount }, … }`.

### Logs

The logs a contract emitted, oldest first, are a history the contract does not have to keep: a
currency's payments, for example. `logs` returns a page of them, as Ethereum's `eth_getLogs` does:

```js
import { topic } from '@ouripoupko/ibc';

// Payments to me: Transfer events whose second indexed argument (to) is my address.
let page = await app.logs(coin, { event: 'Transfer', topics: [null, null, topic(me)] });
for (const log of page.logs) show(log.timestamp, log.args.from, log.args.amount);
while (page.more) page = await app.logs(coin, { from: page.next /* , same filter */ });
// After a reconnection: what was missed, from page.next on.
```

An app needs a permission for the contract's source, as for its events. `page.logs_from` is the first
transaction whose logs the node knows (1, unless it ran the contract before it kept logs).

## A tool: `Ibc`

`Ibc` talks to a node with the agent's own keys: the root key signs transactions, and a key the node
knows (or the root) signs queries. The node's web interface uses it.

```js
import { Ibc, addressOf, newP256Key, p256Signer } from '@ouripoupko/ibc';

const rootKey = await newP256Key();     // in a browser: the root passkey (passkeySigner)
const agent = addressOf(rootKey.publicKey);
const ibc = await Ibc.connect('http://localhost:2611', { agent, root: p256Signer(rootKey) });
await ibc.register();

const compiled = await ibc.compile(source);    // the node compiles; source: { 'Counter.sol': '…' }
const counter = await ibc.deploy({ name: 'counter', ...compiled, constructor: { start: 10 }, source });
await ibc.write(counter, 'increment', { amount: 5 });   // "15"
await ibc.read(counter, 'count');                       // "15"
ibc.close();
```

A contract is an agreement with its own EVM world: the contract you deploy, and those it creates.
`read` and `write` (of `Ibc` and `IbcApp`) take `{ at }`, the address of another contract of the
agreement, to call it; a function is named by its name, or by its signature
(`'pay(address,uint256)'`) if the source has several of that name. The client finds the function in
the ABIs the deploy carries, the node encodes the call, and the root signs the calldata;
`functionOf`, `functionsOf` and `signatureOf` do the finding, and permissions name functions by
signature.

When the node moves to a new URL (the same node, with the same key), connect to it there, register
again, and send `ibc.updateAddress(contract)` for each contract: the partners then reach the node at its
new URL. To move to another node (a new key), register on the new node, and send
`ibc.rotateKey(contract, newNodeUrl, newNodeKey)` to the current one for each contract: the new node
receives each contract's history and takes over. `IbcApp` offers neither: only the root key signs
them.

The signing functions (EIP-712 digests, passkeys, WebCrypto keys, Merkle batches) are exported too, and
from `@ouripoupko/ibc/keys` alone.

## Versions

The client speaks one version of the node's API (`API_VERSION`). A node says, in `node_info` and on its
approval page, which versions it serves, from `minApiVersion` to `apiVersion`; the client refuses a
node that does not serve its version: an older node, or a newer one that no longer serves it.
`servesClient(apiVersion, minApiVersion)` makes that check.

## Documentation

- [Usage guide](https://github.com/ouripoupko/ibc-go/blob/main/docs/usage.md#call-ibc-from-javascript)
- [Identity and keys](https://github.com/ouripoupko/ibc-go/blob/main/docs/keys.md): apps,
  permissions, and the approval page
- [API reference](https://github.com/ouripoupko/ibc-go/blob/main/docs/api.md)

## Development

The source is TypeScript in `src/`; `dist/` is its build, committed because the node serves it to
its own web pages. After changing `src/`: `npm run build`. `npm test` checks that `dist/` is the
build of `src/`, and that the client computes the same digests and addresses as the node.

MIT license. The keccak-256 in `src/vendor` is from [noble-hashes](https://github.com/paulmillr/noble-hashes)
(MIT).
