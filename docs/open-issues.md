# Open issues

The one list of what is missing, undecided or promised. Add an item here when it comes up, and
remove it when it is done or dropped.

- [Designed, not built](#designed-not-built)
- [Not implemented yet](#not-implemented-yet)

## Designed, not built

- **Revoking a node.** A root-signed revocation, ordered in each contract, that partners apply from
  its position. Today a grant ends only when the agent moves to another node. Rare, so it may be
  complicated. Revoking an app already works: the node forgets it.
- **Moving a contract to a newer protocol version.** A contract runs the
  [protocol version](architecture.md#versions) its deploy names, for good. To move it, a new kind of
  record, ordered in the contract like any other, names the new version, which applies from its
  position on: every partner switches at the same record, and a node that does not run the new
  version stops applying the contract there, with `upgrade the node`, rather than going on under the
  old rules. From version 2 on, the version should also be under the state root, so that partners
  that disagree on it disagree on the root: in a storage slot of a reserved system address, as
  Ethereum keeps protocol data (EIP-4788, EIP-2935). Version 1 writes nothing there, so its roots
  stay as they are; an empty slot reads as version 1. Undecided: who may issue the record (any
  member, a vote, or the root contract's own rule, as for membership changes), and whether a node
  that runs a newer version should propose it.
- **Comparing partners' state roots.** Partners agree on the order of records, but nothing compares
  the states they compute from it, except a joining node's check of the history. A partner that
  computes another state (a bug, a corrupt disk, a node of other rules) goes on unnoticed, and
  serves its agents wrong results. The design: each block carries the ledger index of the last
  record its miner applied and the state root after it (not its own records': they are executed
  only once ordered, as CometBFT's `app_hash` lags a block). A node compares the roots others report
  with its own at the same index. If two thirds of the members report another root than its own, it
  stops the contract (no blocks, no reads, no execution), replays the ledger from the start on a
  fresh state, and goes on if it then reaches their root. If it still differs, it stays stopped and
  logs `contract … diverged at index …: upgrade or report`, until a fixed release replays it. If no
  two thirds agree on a root (always so with two members), the contract stops on every node: a bug
  of a release they all run, for a person to fix. Undecided: whether every block carries a root, or
  one in every k.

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
