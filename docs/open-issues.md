# Open issues

The one list of what is missing, undecided or promised. Add an item here when it comes up, and
remove it when it is done or dropped.

- [Designed, not built](#designed-not-built)
- [Not implemented yet](#not-implemented-yet)

## Designed, not built

- **Revoking a node.** A root-signed revocation, ordered in each contract, that partners apply from
  its position. Today a grant ends only when the agent moves to another node. Rare, so it may be
  complicated. Revoking an app already works: the node forgets it.

## Not implemented yet

- **Showing a history.** Transactions are layered and form the
  [DAG of transactions](keys.md#11-the-dag-of-transactions), but nothing yet lets an agent show its
  history to others layer by layer, or lets them check it: inspecting ledgers, verifiable proofs,
  comparing histories to catch a forked one.
- **Frontiers the DAG misses.** A joining agent and a guest send no contract pointers; a guest's node
  takes its own transactions as finalized when a host reports them; an agent that moves to another
  node starts there with an empty frontier.
- **Recovering an identity** whose passkey is lost: future work, through trusted friends.
- **A native app for the root key.** The root passkey belongs to the node's web address for now.
- **Logs from before the upgrade.** A node keeps contract logs (`get_logs`) for what it applies
  since it was upgraded to a version that keeps them. For older transactions, it could replay the
  ledger on a scratch copy, as a joining node checks a history, and keep their logs.
- **Guests' trust in hosts.** A guest's node takes a host's answer to a read as it is. See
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
- **A lost welcome.** A welcome is sent once. If the joining node is down then, a guest must join
  again, and a partner is stuck for good: it is a member, so it cannot join again, and its node does
  not know the contract, so it cannot leave. A contract of two members stops.
  `TestJoinSurvivesLostWelcome` (examples) reproduces it; it is skipped until this is fixed (remove the `t.Skip`). One idea: the
  joining node asks the member it joined through to welcome it again, until it has joined.
- **A contract's own identity.** The root contract is created by its creator at nonce 0 in an empty
  world, so two contracts of one creator have the same `address(this)`, and a contract cannot learn
  its contract id. Should the node expose it? Asked by Eston (GDI-Private #1).
