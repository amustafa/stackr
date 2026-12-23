package engine

import (
	"fmt"
	"reflect"

	"github.com/amustafa/stackr/internal/context"
)

// Disposition is what Submit should do with one branch.
type Disposition int

const (
	// DispNoPush means local and remote already agree.
	DispNoPush Disposition = iota
	// DispPushPlain means an ordinary push suffices — no force, no lease drama.
	DispPushPlain
	// DispPushForce means force-pushing is lossless; RemoteSHA pins the lease.
	DispPushForce
	// DispNeedsDecision means we cannot prove the push is lossless. The user
	// decides. Never reached by accident: every unexpected condition lands here.
	DispNeedsDecision
)

func (d Disposition) String() string {
	switch d {
	case DispNoPush:
		return "up to date"
	case DispPushPlain:
		return "push"
	case DispPushForce:
		return "force push (lossless)"
	default:
		return "needs a decision"
	}
}

// Classification is the verdict for one branch.
type Classification struct {
	Branch      string
	Disposition Disposition

	// LocalSHA is the commit the local branch held when we looked. The verdict
	// is about this commit and no other: whoever acts on it must check the
	// branch still stands here.
	LocalSHA string

	// RemoteSHA is the commit the remote held when we looked. It pins the push
	// lease, so it must be the value we actually reasoned about — not whatever
	// the remote-tracking ref says at push time. Empty when the remote ref is
	// absent, which is the correct "expect nothing" lease for a first push.
	RemoteSHA string

	// Reason explains a DispNeedsDecision to the user.
	Reason string

	// RemoteOnly lists the remote commits with no local equivalent. Populated
	// for DispNeedsDecision so remediation can cherry-pick exactly these.
	RemoteOnly []string

	// RemoteAdded is true when the remote still holds everything this clone
	// left there and somebody only added commits on top. RemoteOnly then names
	// the additions local lacks, and bringing them down settles the branch.
	RemoteAdded bool

	// RemoteRewritten is set when the remote no longer holds what this clone
	// last left there: somebody else replaced it, whatever shape the result
	// has. Sync never brings such a remote down by itself.
	RemoteRewritten bool

	// EvidenceUnclear is set when this clone's own records cannot say which of
	// two commits it last left on the remote, and the answer changes the
	// verdict. Sync never brings such a remote down by itself.
	EvidenceUnclear bool
}

// maxUnmatchedCommits caps tier 2. Beyond this the branches have diverged so
// far that a per-commit replay is both slow and pointless — a human should look.
const maxUnmatchedCommits = 50

// ClassifyBranch decides whether pushing a branch over its remote would lose
// anything. It has no side effects.
//
// The ladder is ordered cheapest and most authoritative first. Only tier 0 (the
// Push Record) is sound; the content tiers below it are heuristics that exist to
// avoid prompting for the cases GitHub itself creates. Every unexpected
// condition resolves to DispNeedsDecision — being wrong in the direction of
// asking is free, being wrong in the direction of forcing is not. See ADR-0014.
func ClassifyBranch(c *context.Context, remote, branch string) (Classification, error) {
	left, alt, unclear := lastLeftOnRemote(c, remote, branch)
	res, err := classifyAgainst(c, remote, branch, left)
	if err != nil || !unclear {
		return res, err
	}

	// Two commits could each be what we last left there. Whichever it really
	// was, its verdict is one of these two, so a verdict they share stands.
	other, err := classifyAgainst(c, remote, branch, alt)
	if err != nil {
		return res, err
	}
	sameLook := res.LocalSHA == other.LocalSHA && res.RemoteSHA == other.RemoteSHA
	if sameLook && res.Disposition == other.Disposition && res.Disposition != DispNeedsDecision {
		return res, nil
	}
	if reflect.DeepEqual(res, other) {
		return res, nil
	}

	was := "nothing"
	if left != "" {
		was = abbrev(left)
	}
	unsure := Classification{
		Branch:          branch,
		Disposition:     DispNeedsDecision,
		LocalSHA:        res.LocalSHA,
		RemoteSHA:       res.RemoteSHA,
		EvidenceUnclear: true,
		Reason: fmt.Sprintf("this clone's records do not settle whether it last left %s or %s on the remote, which now holds %s",
			was, abbrev(alt), abbrev(res.RemoteSHA)),
	}
	unsure.RemoteOnly, _ = c.Git.RemoteOnlyCommits(branch, remote+"/"+branch)
	return unsure, nil
}

// classifyAgainst is ClassifyBranch given what this clone last left on the
// remote; "" when it has no claim.
func classifyAgainst(c *context.Context, remote, branch, left string) (Classification, error) {
	res := Classification{Branch: branch}

	localSHA, err := c.Git.RevParse(branch)
	if err != nil {
		return res, fmt.Errorf("cannot resolve %s: %w", branch, err)
	}
	res.LocalSHA = localSHA

	remoteRef := remote + "/" + branch
	exists, _ := c.Git.RemoteBranchExists(remote, branch)
	if !exists {
		// Nothing to overwrite. The empty-expect lease still asserts the ref is
		// absent, which closes the race where someone creates it first.
		res.Disposition = DispPushPlain
		return res, nil
	}

	remoteSHA, err := c.Git.RevParse(remoteRef)
	if err != nil {
		return res, fmt.Errorf("cannot resolve %s: %w", remoteRef, err)
	}
	res.RemoteSHA = remoteSHA

	if localSHA == remoteSHA {
		res.Disposition = DispNoPush
		return res, nil
	}

	// Remote is behind us and contained: a plain fast-forward.
	//
	// Note this is exactly the shape a collaborator's "drop a commit and force
	// push" also takes, and no content test can tell the two apart. Tier 0 can,
	// so consult the Push Record before trusting the fast-forward.
	if anc, err := c.Git.IsAncestor(remoteSHA, localSHA); err == nil && anc {
		// A remote that only gained commits since we left it is no rewind, and
		// local holds those commits by ancestry.
		if left != "" && left != remoteSHA && !isAncestor(c, left, remoteSHA) {
			res.Disposition = DispNeedsDecision
			res.Reason = fmt.Sprintf("the remote was rewound: we last left %s there, it now holds %s",
				abbrev(left), abbrev(remoteSHA))
			return res, nil
		}
		res.Disposition = DispPushPlain
		return res, nil
	}

	// We are strictly behind. Pushing would be a no-op at best; the user should
	// pull instead.
	if anc, err := c.Git.IsAncestor(localSHA, remoteSHA); err == nil && anc {
		res.Disposition = DispNeedsDecision
		res.Reason = "the remote is ahead of your local branch"
		// Ahead of local is not the same as only added to: if the remote no
		// longer holds what we last left there, somebody rewrote it, and it
		// merely happens to descend from where local now stands.
		if left != "" && left != remoteSHA && !isAncestor(c, left, remoteSHA) {
			res.RemoteRewritten = true
			res.Reason = fmt.Sprintf("somebody else rewrote this branch: we last left %s there, it now holds %s",
				abbrev(left), abbrev(remoteSHA))
		}
		return res, nil
	}

	// ---- Ref Divergence from here on. Force would be required. ----

	// Tier 0: the only sound test, with four outcomes.
	//
	//   match    — the remote still holds what we left there, so everything on
	//              it is ours and overwriting it loses nothing.
	//   added to — the remote descends from what we left there, so nothing of
	//              ours was removed and what somebody else wrote is exactly the
	//              commits on top. Each one is either already in our branch or
	//              has to come down first.
	//   mismatch — somebody else rewrote the remote. Stop. The content tiers
	//              below CANNOT clear this: if the collaborator's write dropped
	//              a commit and our branch was independently restacked, their
	//              deletion sits outside the merge base entirely, so the merge
	//              is a no-op and every content test reports "safe" while
	//              force-pushing resurrects the commit they removed. Absence of
	//              evidence is not evidence of absence here.
	//   absent   — we have never pushed this branch from this clone, so we have
	//              no claim either way; fall through to the heuristics.
	switch {
	case left == remoteSHA:
		res.Disposition = DispPushForce
		return res, nil
	case left != "" && isAncestor(c, left, remoteSHA):
		return classifyRemoteAdditions(c, res, branch, left, remoteSHA)
	case left != "":
		res.Disposition = DispNeedsDecision
		res.RemoteRewritten = true
		res.Reason = fmt.Sprintf("somebody else pushed to this branch: we last left %s there, it now holds %s",
			abbrev(left), abbrev(remoteSHA))
		res.RemoteOnly, _ = c.Git.RemoteOnlyCommits(branch, remoteRef)
		return res, nil
	}

	// Tiers 1 and 2 are content heuristics, reached only when tier 0 has nothing
	// to say. They can promote "we don't know" to "probably fine"; they are
	// never consulted to overturn a tier-0 mismatch.
	if !c.Git.SupportsMergeTreeWriteTree() {
		res.Disposition = DispNeedsDecision
		res.Reason = "git is too old for `merge-tree --write-tree` (needs 2.38+) to check this safely"
		return res, nil
	}

	if _, err := c.Git.MergeBase(branch, remoteRef); err != nil {
		res.Disposition = DispNeedsDecision
		res.Reason = "local and remote share no history"
		return res, nil
	}

	localTree, err := c.Git.TreeOf(branch)
	if err != nil {
		return res, err
	}

	// Tier 1: would merging the remote in change our tree at all?
	merged, err := c.Git.MergeTreeWriteTree(branch, remoteRef)
	if err != nil {
		res.Disposition = DispNeedsDecision
		res.Reason = "could not compare against the remote: " + err.Error()
		return res, nil
	}
	if !merged.Clean {
		res.Disposition = DispNeedsDecision
		res.Reason = "the remote conflicts with your local branch"
		res.RemoteOnly, _ = c.Git.RemoteOnlyCommits(branch, remoteRef)
		return res, nil
	}
	if merged.Tree != localTree {
		res.Disposition = DispNeedsDecision
		res.Reason = "the remote has changes your branch does not contain"
		res.RemoteOnly, _ = c.Git.RemoteOnlyCommits(branch, remoteRef)
		return res, nil
	}

	// Tier 2: tier 1 compares net diffs, so a pair of remote commits that cancel
	// out — most commonly a commit and its revert — is invisible to it. Replay
	// each unmatched remote commit on its own; a revert shows up as a deletion.
	remoteOnly, err := c.Git.RemoteOnlyCommits(branch, remoteRef)
	if err != nil {
		res.Disposition = DispNeedsDecision
		res.Reason = "could not enumerate remote commits: " + err.Error()
		return res, nil
	}
	if len(remoteOnly) > maxUnmatchedCommits {
		res.Disposition = DispNeedsDecision
		res.Reason = fmt.Sprintf("%d remote commits have no local equivalent — too many to check", len(remoteOnly))
		res.RemoteOnly = remoteOnly
		return res, nil
	}

	for _, sha := range remoteOnly {
		contained, reason := commitAlreadyContained(c, branch, localTree, sha)
		if contained {
			continue
		}
		res.Disposition = DispNeedsDecision
		res.Reason = reason
		res.RemoteOnly = remoteOnly
		return res, nil
	}

	res.Disposition = DispPushForce
	return res, nil
}

// commitAlreadyContained reports whether replaying one remote commit onto the
// branch would be a no-op — i.e. its effect is already present locally.
//
// Merge commits are compared against their first parent, which asks what the
// merge itself brought in. That is the right question for a "Update branch"
// merge and the only well-defined one for an octopus merge.
func commitAlreadyContained(c *context.Context, branch, localTree, sha string) (bool, string) {
	if c.Git.IsRootCommit(sha) {
		return false, fmt.Sprintf("remote commit %s is a root commit and cannot be checked", abbrev(sha))
	}

	parent, err := c.Git.FirstParent(sha)
	if err != nil {
		return false, fmt.Sprintf("could not resolve the parent of remote commit %s", abbrev(sha))
	}

	replayed, err := c.Git.MergeTreeOnto(parent, branch, sha)
	if err != nil {
		return false, fmt.Sprintf("could not replay remote commit %s: %v", abbrev(sha), err)
	}
	if !replayed.Clean {
		return false, fmt.Sprintf("remote commit %s conflicts with your branch", abbrev(sha))
	}
	if replayed.Tree != localTree {
		return false, fmt.Sprintf("remote commit %s is not contained in your branch", abbrev(sha))
	}
	return true, ""
}

// lastLeftOnRemote returns the commit this clone last left on remote/branch, or
// "" when it has no evidence of ever writing there.
//
// Two local witnesses can say so: the Push Record, written by stackr, and the
// remote-tracking ref's reflog, where git itself logs every push from this
// clone. The reflog matters because a push made outside stackr — a raw
// `git push`, an agent, another tool — never reaches the Push Record, and
// without it stackr would call its own clone's push somebody else's.
//
// The later of the two wins. An older push must not be preferred: a remote that
// descends from something we pushed long ago says nothing about what became of
// our later pushes. A record with no timestamp is therefore never overruled by
// a push with a different commit.
//
// A push from before the local branch existed is not this branch's push.
//
// Both witnesses keep time in whole seconds, and a reflog loses its oldest
// entries to expiry, so the two questions above cannot always be answered.
// Then unclear is set and alt is the push that may or may not be the answer;
// left is the answer without it.
func lastLeftOnRemote(c *context.Context, remote, branch string) (left, alt string, unclear bool) {
	rec := c.Store.PushRecordFor(remote, branch)
	push, ok := c.Git.LastOwnPush(remote, branch)
	if !ok || push.SHA == rec {
		return rec, "", false
	}

	tied := false
	if rec != "" {
		at := c.Store.PushRecordTimeFor(remote, branch)
		switch {
		case at.IsZero() || push.At.Unix() < at.Unix():
			return rec, "", false
		case push.At.Unix() == at.Unix():
			// Written in the same second: either could be the later one.
			tied = true
		}
	}

	// The reflog belongs to the remote-tracking ref and outlives the local
	// branch, so a name that was deleted and reused would inherit the pushes
	// of the branch that had it before — the claim deleting a branch exists to
	// drop. Only a push made since this branch came to be counts.
	oldest, created, known := c.Git.BranchReflogStart(branch)
	switch {
	case !known:
		// No way to tell when the branch began: the push is not evidence.
		return rec, "", false
	case push.At.Before(oldest) && created:
		return rec, "", false
	case push.At.Before(oldest):
		// The branch is older than its reflog now reaches, by an unknown
		// amount. The push may be its own or an earlier namesake's.
		return rec, push.SHA, true
	}

	if tied {
		return rec, push.SHA, true
	}
	return push.SHA, "", false
}

func isAncestor(c *context.Context, ancestor, descendant string) bool {
	anc, err := c.Git.IsAncestor(ancestor, descendant)
	return err == nil && anc
}

// classifyRemoteAdditions settles a remote that holds everything we left on it
// plus commits somebody added on top.
//
// Because the remote descends from left, the additions are the whole of what
// was written there by anyone else. If our branch already carries each one,
// forcing loses nothing. Otherwise they come down first.
func classifyRemoteAdditions(c *context.Context, res Classification, branch, left, remoteSHA string) (Classification, error) {
	res.Disposition = DispNeedsDecision
	res.RemoteAdded = true

	if !c.Git.SupportsMergeTreeWriteTree() {
		res.Reason = "git is too old for `merge-tree --write-tree` (needs 2.38+) to check this safely"
		return res, nil
	}
	added, err := c.Git.RevListBetween(left, remoteSHA)
	if err != nil {
		res.Reason = "could not enumerate the new remote commits: " + err.Error()
		return res, nil
	}
	if len(added) > maxUnmatchedCommits {
		res.Reason = fmt.Sprintf("%d new commits on the remote — too many to check", len(added))
		res.RemoteOnly = added
		return res, nil
	}
	localTree, err := c.Git.TreeOf(branch)
	if err != nil {
		return res, err
	}

	// From the first commit we lack onwards, take them all: a later commit may
	// be a no-op on our branch only because the earlier one is missing, as a
	// revert of it would be.
	for i, sha := range added {
		if contained, _ := commitAlreadyContained(c, branch, localTree, sha); contained {
			continue
		}
		res.RemoteOnly = added[i:]
		res.Reason = fmt.Sprintf("the remote has %s your branch does not contain",
			plural(len(res.RemoteOnly), "new commit", "new commits"))
		return res, nil
	}

	res.Disposition = DispPushForce
	res.RemoteOnly = nil
	return res, nil
}
