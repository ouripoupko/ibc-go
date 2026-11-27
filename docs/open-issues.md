# Open issues

The one list of what is missing, undecided or promised. Add an item here when it comes up, and
remove it when it is done or dropped.

- [Decisions to make](#decisions-to-make)
- [Promised](#promised)
- [Designed, not built](#designed-not-built)
- [Not implemented yet](#not-implemented-yet)

## Decisions to make

- **`@` in source paths.** The source-path check (`identity/sources.go`) refuses `@`, so npm-style
  imports (`@semaphore-protocol/...`) must be renamed under another folder. Allowing them only widens
  what is accepted, but partners must agree on which sources are valid, so all nodes would need to
  upgrade together. See [GDI-Private #1](https://github.com/young-world-federalists/GDI-Private/issues/1).
- **The contract size limit.** 24,576 bytes, from go-ethereum's current fork rules. Their Amsterdam
  rules raise it to 64 KiB. It is a change to the execution rules, so it depends on the
  [execution rules version](#not-implemented-yet). Large contracts can be split into child contracts
  today. See [GDI-Private #1](https://github.com/young-world-federalists/GDI-Private/issues/1).

## Promised

- **Large integers in the JS client.** The node sends integers exactly, as JSON numbers, but
  `JSON.parse` (and `res.json()` in `js/src/ibc.ts`) rounds anything above 2⁵³. Parse responses
  with access to the number's source text and return a `BigInt` where a JavaScript number would
  lose precision. No change on the node or the wire. Check browser support first. Promised in
  [GDI-Private #1](https://github.com/young-world-federalists/GDI-Private/issues/1).

## Designed, not built

- **One approval for an app, with Merkle grants.** One root signature over a Merkle tree of typed
  leaves (registration, connecting the app, consents, grants, deploys), so a new app needs one
  passkey prompt. For each call, partners receive only the grant leaf for that function and its
  proof path. This replaces the current flat `batch` list. Leaves always name the agent's node,
  never a browser key ([trust model](keys.md#3-what-partners-check)). The next upgrade wipes the
  two live servers, so no period accepting both formats is needed.
- **The app proposes its default permissions.** Today an app can propose only `public`. With this,
  it would also propose which functions start ticked. The node shows every detail, and the user can
  overrule.
- **Sign-in in one prompt.** Choosing the passkey could also sign the page's key (and the app's
  request), instead of using a second prompt. It needs leaves that don't name the agent; the agent
  comes from the signing key.
- **Revoking a node.** A root-signed revocation, ordered in each contract, that partners apply from
  its position. Today a grant ends only when the agent moves to another node. Rare, so it may be
  complicated. Revoking an app already works: the node forgets it.

## Not implemented yet

- **The personal ledger** of the ssDA paper: one DAG per agent with same-contract and same-agent
  pointers, linking an agent's actions across contracts.
- **Recovering an identity** whose passkey is lost: future work, through trusted friends.
- **A native app for the root key.** The root passkey belongs to the node's web address for now.
- **Contract events.** Logs emitted by contracts are discarded.
- **Guests' trust in hosts.** A guest's node takes a host's answer to a read as it is, and is not
  told when the guest is removed (it learns at its next call). See
  [guests](consensus.md#11-guests).
- **Unverified refusals.** A `join_result` refusal is accepted from any node, so a stranger could
  tell a joining agent that it was refused. The welcome's configuration is trusted from the
  welcoming member's node; the ledger replayed from it is checked transaction by transaction.
- **Duplicates after recovery.** Records applied again after a crash publish their replies again;
  clients must tolerate duplicate events.
- **Execution rules version.** Records do not yet say which execution rules (EVM fork, gas limit,
  block context) interpret them.
- **Consensus variants.** No timeout in eventual synchrony, and no asynchronous variant with a
  shared coin. The finality window is an [open issue](consensus.md#open-issue-the-finality-window).
- **Packaging.** No Dockerfile or compose file yet.
