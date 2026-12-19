// Package roles is who a caller is to the lab, and which of them may open a
// page or take an action. labd decides a caller's kind; nothing here knows
// of labd's data or of its pages.
package roles

// Kind is who is asking, in the order of the interface's table.
type Kind int

const (
	SignedOut Kind = iota
	NoRole
	External
	MTeam
	Maintainer
	Admin
)

// Kinds are the six.
var Kinds = []Kind{SignedOut, NoRole, External, MTeam, Maintainer, Admin}

func (k Kind) String() string {
	return [...]string{"Signed out", "Signed in, no role", "External volunteer", "M team member", "Maintainer", "Admin"}[k]
}

// Access is the set of kinds that may open a page.
type Access uint8

func only(kinds ...Kind) Access {
	var a Access
	for _, k := range kinds {
		a |= 1 << k
	}
	return a
}

var (
	Anyone      = only(Kinds...)
	SignedIn    = only(NoRole, External, MTeam, Maintainer, Admin)
	NoRoleOnly  = only(NoRole)
	Volunteers  = only(External)
	MTeamUp     = only(MTeam, Maintainer, Admin)
	Maintainers = only(Maintainer, Admin)
	Admins      = only(Admin)
)

// Allows reports whether a viewer of kind k may open the page.
func (a Access) Allows(k Kind) bool { return a&(1<<k) != 0 }
