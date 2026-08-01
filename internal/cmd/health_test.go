package cmd

import (
	"errors"
	"reflect"
	"testing"
)

func TestHealthDatabaseNamesSelectsOnlyConfiguredServedDatabases(t *testing.T) {
	previousOwners := collectHealthDatabaseOwners
	previousVerify := verifyHealthDatabases
	t.Cleanup(func() {
		collectHealthDatabaseOwners = previousOwners
		verifyHealthDatabases = previousVerify
	})
	collectHealthDatabaseOwners = func(string) map[string]string {
		return map[string]string{"casimir": "casimir rig beads", "hq": "town beads", "ghost": "ghost rig beads"}
	}
	verifyHealthDatabases = func(_ string, port int, expected []string) ([]string, []string, error) {
		if port != 3307 {
			t.Fatalf("verify port = %d, want 3307", port)
		}
		if want := []string{"casimir", "ghost", "hq"}; !reflect.DeepEqual(expected, want) {
			t.Fatalf("verify expected = %#v, want %#v", expected, want)
		}
		return []string{"casimir", "hq", "orphan", "information_schema"}, []string{"ghost"}, nil
	}

	got, missing, err := healthDatabaseNames("/town", 3307)
	if err != nil {
		t.Fatalf("healthDatabaseNames() error = %v", err)
	}
	want := []string{"casimir", "hq"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("healthDatabaseNames() available = %#v, want %#v", got, want)
	}
	if wantMissing := []string{"ghost"}; !reflect.DeepEqual(missing, wantMissing) {
		t.Fatalf("healthDatabaseNames() missing = %#v, want %#v", missing, wantMissing)
	}
	for _, invalid := range []string{"gt", "mo", "orphan", "ghost"} {
		for _, name := range got {
			if name == invalid {
				t.Fatalf("healthDatabaseNames() selected invalid database %q", invalid)
			}
		}
	}
}

func TestHealthDatabaseNamesReturnsDiscoveryFailure(t *testing.T) {
	previousOwners := collectHealthDatabaseOwners
	previousVerify := verifyHealthDatabases
	t.Cleanup(func() {
		collectHealthDatabaseOwners = previousOwners
		verifyHealthDatabases = previousVerify
	})
	collectHealthDatabaseOwners = func(string) map[string]string {
		return map[string]string{"hq": "town beads"}
	}
	verifyHealthDatabases = func(string, int, []string) ([]string, []string, error) {
		return nil, nil, errors.New("catalog unavailable")
	}

	got, missing, err := healthDatabaseNames("/town", 3307)
	if err == nil || err.Error() != "catalog unavailable" {
		t.Fatalf("healthDatabaseNames() = (%#v, %#v, %v), want typed caller-visible error", got, missing, err)
	}
}
