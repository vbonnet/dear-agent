package mergeloop

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"
)

func TestUpdateDeadline(t *testing.T) {
	for _, mode := range []string{"pending", "unreadable", "mixed", "missing", "future"} {
		t.Run(mode, func(t *testing.T) {
			prs := behindPRs(1, 2, 3, 4)
			d, tr, reb, now := laneDriver(t, prs, 2)
			var freed []int
			d.Deps.Audit = func(e AuditEvent) {
				if e.Action == "update_slot_released" {
					freed = append(freed, e.PR)
				}
			}
			laneTick(t, d)
			for i := range 2 {
				prs[i].HeadSHA = "new"
				prs[i].Checks = []Check{reqCheck("mac", CheckPending)}
				switch mode {
				case "future":
					tr.Get(prs[i].Number, *now).LastRebaseAt = now.Add(24 * time.Hour)
				case "missing":
					prs[i].Checks = nil
				case "unreadable":
					prs[i].Checks = nil
					prs[i].CheckProjectionError = "offline"
				case "mixed":
					prs[i].Checks = append(prs[i].Checks, reqCheck("linux", CheckFail))
				}
			}
			laneTick(t, d)
			*now = now.Add(31 * time.Minute)
			if res := laneTick(t, d); res.Rebased != 0 || res.Stalled != 0 {
				t.Fatalf("early update or stall: %+v", res)
			}
			*now = now.Add(89 * time.Minute)
			laneTick(t, d)
			if !slices.Equal(reb.calls, []int{1, 2, 3, 4}) || !slices.Equal(freed, []int{1, 2}) {
				t.Fatalf("updates %v, released %v", reb.calls, freed)
			}
			restarted, err := LoadTracker(d.Repo, tr.path)
			if err != nil {
				t.Fatal(err)
			}
			d.Tracker = restarted
			d.Deps.Lister = &fakeLister{prs: prs[:2]}
			*now = now.Add(time.Hour)
			if laneTick(t, d).Rebased != 0 || len(freed) != 2 {
				t.Fatal("expired slot reacquired or reported twice")
			}
		})
	}
}

type reportedUpdate struct{ *fakeRebaser }

func (r reportedUpdate) RebaseHead(ctx context.Context, repo string, n int) (string, error) {
	return "updated", r.Rebase(ctx, repo, n)
}

func TestUpdateReplacement(t *testing.T) {
	for _, mode := range []string{"push", "draft", "absent", "retarget"} {
		t.Run(mode, func(t *testing.T) {
			prs := behindPRs(1, 2)
			prs[0].BaseRefName, prs[0].HeadSHA = "main", "before"
			d, _, reb, now := laneDriver(t, prs, 1)
			d.Deps.Rebaser = reportedUpdate{reb}
			laneTick(t, d)
			prs[0].HeadSHA, prs[0].MergeStateStatus = "updated", "BLOCKED"
			prs[0].Checks = []Check{reqCheck("mac", CheckPending)}
			switch mode {
			case "push":
				prs[0].HeadSHA = "author"
			case "draft":
				prs[0].IsDraft = true
			case "absent":
				d.Deps.Lister = &fakeLister{prs: prs[1:]}
			case "retarget":
				prs[0].BaseRefName = "other"
			}
			*now = now.Add(time.Minute)
			laneTick(t, d)
			if !slices.Equal(reb.calls, []int{1, 2}) {
				t.Errorf("obsolete reservation: %v", reb.calls)
			}
			prs[0].IsDraft, prs[0].BaseRefName = false, "main"
			d.Deps.Lister = &fakeLister{prs: append(prs[:1:1], behindPRs(3)...)}
			*now = now.Add(d.RebaseCooldown)
			if laneTick(t, d).Rebased != 1 {
				t.Error("old reservation revived")
			}
		})
	}
}

func TestUpdateLegacyTracker(t *testing.T) {
	prs := behindPRs(1, 2)
	d, tr, _, now := laneDriver(t, prs, 1)
	data := `{"owner/repo":{"1":{"number":1,"last_rebase_at":"2026-06-15T12:00:00Z"}}}`
	if err := os.WriteFile(tr.path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadTracker(d.Repo, tr.path)
	if err != nil {
		t.Fatal(err)
	}
	d.Tracker = loaded
	*now = now.Add(31 * time.Minute)
	prs[0].Checks = []Check{reqCheck("mac", CheckPending)}
	if laneTick(t, d).Rebased != 0 {
		t.Error("lost a recent update on upgrade")
	}
}

func TestUpdateTrackerRejectsNull(t *testing.T) {
	_, tr, _, _ := laneDriver(t, nil, 1)
	for _, data := range []string{`null`, `{"owner/repo":null}`, `{"owner/repo":{"1":null}}`} {
		if err := os.WriteFile(tr.path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadTracker("owner/repo", tr.path); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
}

func TestUpdateWaitsForFreshChecks(t *testing.T) {
	prs := behindPRs(1)
	prs[0].HeadSHA = "before"
	prs[0].Checks = []Check{reqCheck("ci", CheckPass)}
	d, _, reb, now := laneDriver(t, prs, 2)
	laneTick(t, d)
	*now = now.Add(d.RebaseCooldown)
	if laneTick(t, d).Rebased != 0 {
		t.Error("used checks on the previous head")
	}
	prs[0].HeadSHA, prs[0].Checks = "after", nil
	if laneTick(t, d).Rebased != 0 {
		t.Error("assumed missing checks passed")
	}
	prs[0].Checks = []Check{reqCheck("ci", CheckPending)}
	laneTick(t, d)
	prs[0].Checks = []Check{reqCheck("ci", CheckPass), {Verdict: CheckPending}}
	laneTick(t, d)
	if !slices.Equal(reb.calls, []int{1, 1}) {
		t.Errorf("expected one retry after required checks settled, got %v", reb.calls)
	}
}
