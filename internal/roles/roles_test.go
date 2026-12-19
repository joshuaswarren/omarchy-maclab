package roles

import (
	"slices"
	"testing"
)

func TestEachKindSaysWhoItIs(t *testing.T) {
	want := []string{"Signed out", "Signed in, no role", "External volunteer", "M team member", "Maintainer", "Admin"}
	if len(Kinds) != len(want) {
		t.Fatalf("%d kinds, want %d", len(Kinds), len(want))
	}
	for i, k := range Kinds {
		if int(k) != i || k.String() != want[i] {
			t.Errorf("kind %d is %d and says %q, want %q", i, k, k, want[i])
		}
	}
}

func TestEachSetAllowsItsKindsAndNoOther(t *testing.T) {
	for name, c := range map[string]struct {
		set  Access
		want []Kind
	}{
		"Anyone":      {Anyone, []Kind{SignedOut, NoRole, External, MTeam, Maintainer, Admin}},
		"SignedIn":    {SignedIn, []Kind{NoRole, External, MTeam, Maintainer, Admin}},
		"NoRoleOnly":  {NoRoleOnly, []Kind{NoRole}},
		"Volunteers":  {Volunteers, []Kind{External}},
		"MTeamUp":     {MTeamUp, []Kind{MTeam, Maintainer, Admin}},
		"Maintainers": {Maintainers, []Kind{Maintainer, Admin}},
		"Admins":      {Admins, []Kind{Admin}},
	} {
		for _, k := range Kinds {
			if got, want := c.set.Allows(k), slices.Contains(c.want, k); got != want {
				t.Errorf("%s allows %s: %v, want %v", name, k, got, want)
			}
		}
	}
}
