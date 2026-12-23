# Force-push safety by record-keeping, not content inspection

Because **Restack** rewrites SHAs, nearly every **Submit** of a stacked branch needs a force push. Blind forcing destroys a collaborator's work; refusing to force makes the tool unusable. So submit has to answer, per branch: *would force-pushing local over the remote lose anything?*

The obvious framing is to answer it by **inspecting the two branches** — compare commits, or compare content. Both fail, and the second failure is the one that matters.

## Decision

Answer it primarily from a **Push Record**: the SHA *this clone* last left on the branch's remote ref. If the remote still equals that SHA, everything on it is ours by construction, and force-pushing is lossless — no inference required. Content inspection is retained only as a *fallback* for when the record is absent or stale (fresh clone, another machine, someone else pushed).

The Push Record is **local-only**, stored beside rebase/undo state rather than in the shared metadata at `refs/stackr/data`. Its meaning is "*we* put that there", so a record travelling between clones would let one developer's push authorise another developer's force push over it — converting the only sound check into the most dangerous one.

The Push Record has **three** outcomes, and the difference between the last two is load-bearing:

- **Matches** — provably ours, force.
- **Differs** — somebody else wrote. Stop. The content tiers may not clear this.
- **Absent** — this clone has never pushed the branch, by stackr or by git, and has no claim either way; fall through to the heuristics.

### Two refinements to "differs"

A push made outside stackr — a raw `git push`, an agent, another tool — never writes the Push Record, so the record alone would call this clone's own push somebody else's. Git already keeps the missing fact: every push from this clone is logged as `update by push` in the remote-tracking ref's reflog, which is as local as the record and carries the same meaning. So "what we last left there" is the later of the Push Record and the newest such reflog entry. The later one, never merely any one: a remote that descends from something we pushed long ago says nothing about what became of our later pushes, so a record with no timestamp is never overruled by a push of a different commit. And only a push made since the local branch came to be: the reflog belongs to the remote-tracking ref and outlives the local branch, so a name that is deleted and reused would otherwise inherit the claim that deleting a branch exists to drop. Deleting a branch through stackr empties that reflog as well.

Both witnesses keep time in whole seconds, and a reflog loses its oldest entries to expiry, so sometimes neither question has an answer: a record and a push of a different commit fall in the same second, or the push is older than anything left of the branch's own reflog. Then there are two candidates for what we last left there. The branch is judged against each, and only a verdict the two share stands; otherwise it needs a decision, and sync leaves it alone.

When the remote is not what we last left but **descends from it**, nobody removed anything of ours, and what somebody else wrote is exactly the commits on top. That is the one shape in which content can be trusted, because the objection below is about deletions and a descendant has none. Each added commit is replayed alone onto local: if every one is a no-op, forcing is lossless; otherwise the commits from the first missing one onwards have to come down first (from the first, because a later commit can be a no-op only for want of the earlier one, as a revert is). `sr sync` offers to bring them down; `sr submit` asks.

A remote that neither equals nor descends from what we last left was rewritten by somebody else, and still stops.

Fallback tiers, reached only when the record is absent, each failing conservative (any unexpected exit, unrelated histories, or missing merge base prompts):

1. **Whole-branch containment** — `git merge-tree --write-tree B origin/B`; if the merged tree equals local's tree, the remote contributes nothing.
2. **Per-commit replay** — for each remote commit with no patch-equivalent locally, replay it alone onto local; a no-op means it is already contained.

Why a mismatch is not clearable: if a collaborator force-pushes with a commit **removed** while our branch is independently restacked, their deletion falls outside the merge base entirely. The merge becomes a no-op, every content test reports "nothing to lose", and force-pushing resurrects exactly what they deleted. Absence of evidence is not evidence of absence — and a deletion leaves no evidence at all.

## Alternatives considered

- **Ancestry (`HasDiverged`)** — true after every restack, so it would prompt on every submit of every branch. It measures **Ref Divergence**, which carries no information here.
- **Patch-id equivalence (`git cherry`)** — false-positives on `sr absorb`, `sr split`, and even plain restacks: `git patch-id` hashes context lines, so a trunk edit merely *adjacent* to a branch hunk changes the id. It also goes blind whenever N commits collapse into 1, which is why `SquashMergedUpstream` had to exist alongside `AllCommitsUpstream`.
- **Content inspection as the primary check** — rejected because two pairs of situations are provably indistinguishable from ref contents alone: "I amended my own commit" vs "a colleague amended it", and "I deliberately dropped a commit" vs "a colleague pushed one". The distinguishing fact is *who wrote it*, which is not in the trees. The collaborator-deleted-a-commit case is the sharpest: the remote becomes a strict ancestor of local, so every content test says "safe" and git does not even require a force — the branch is silently resurrected. Only the Push Record catches it.

## Consequences

- A clone that has never pushed a branch falls through to heuristics, which is correct: it has no grounds to claim the remote is its own work.
- The record must be garbage-collected wherever the graph drops a branch, or a recreated branch name inherits a stale claim.
- Every operation that settles local against remote writes it — including "overwrite local with remote", which is not a push. Replaying the remote's new commits onto a rewritten local branch settles it the same way: local then holds everything that remote commit does.
- Restacking cannot perturb tier 1, since the record concerns the remote and rewriting local touches neither side of the comparison. This is what lets **Preflight** restack freely mid-loop.
- `--force-with-lease` must be pinned to the inspected SHA (`--force-with-lease=refs/heads/<B>:<sha>`). The unqualified form compares against the remote-tracking ref, which the preflight fetch has just updated, making the lease vacuous — verified empirically to destroy a collaborator's commit.
