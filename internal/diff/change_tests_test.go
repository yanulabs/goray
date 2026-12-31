package diff

import "testing"

func TestChangeImpactModifiedTestIsRunnable(t *testing.T) {
	root := setupImpactRepo(t)
	writeImpactFile(t, root, "api/api_test.go", `package api

import "testing"

func TestStable(t *testing.T) {
	if Stable(1) != 2 {
		t.Fatal("stable")
	}
}

func TestUntouched(t *testing.T) {
	if Untouched() != 2 {
		t.Fatal("untouched")
	}
}
`)

	report := buildImpact(t, root, ChangeImpactOptions{})
	if len(report.Changes) != 1 {
		t.Fatalf("changes = %v", changeIDs(report))
	}
	change := report.Changes[0]
	if change.Name != "TestStable" || change.Kind != "func" || change.Change != ChangeModified {
		t.Fatalf("test change = %+v", change)
	}
	if change.ExportedAPI || change.BreakingAPI {
		t.Fatalf("test change API flags = %+v", change)
	}
	if len(change.Tests) != 1 || change.Tests[0].Name != "TestStable" || change.Tests[0].Depth != 0 {
		t.Fatalf("test reach = %+v", change.Tests)
	}
	if change.Untested {
		t.Fatalf("changed test reported untested: %+v", change)
	}
}
