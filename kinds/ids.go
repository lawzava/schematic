package kinds

import (
	"encoding/json"
	"fmt"

	"github.com/lawzava/schematic/model"
)

func withStableIDs(d Definition) Definition {
	d.Check = validateStableIDs
	return d
}

// IDs are identities within a block, including across different tables. Only
// catalog-defined identities count; IDs in arbitrary application defaults do not.
func validateStableIDs(n model.Node, _ ModelView) []Problem {
	type identity struct{ ID string }
	var cfg struct {
		Tables []struct {
			ID      string
			Columns []identity
			Indexes []identity
		}
		Roles         []identity
		ProfileFields []identity
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return []Problem{{NodeID: n.ID, Message: "Cannot read stable IDs from config."}}
	}
	seen := make(map[string]string)
	var problems []Problem
	check := func(id, path string) {
		if previous, exists := seen[id]; exists {
			problems = append(problems, Problem{NodeID: n.ID, Message: fmt.Sprintf("ID %q at %s is already used at %s. Use a unique stable ID for each item.", id, path, previous)})
		} else {
			seen[id] = path
		}
	}
	for i, table := range cfg.Tables {
		path := fmt.Sprintf("/tables/%d", i)
		check(table.ID, path+"/id")
		for j, column := range table.Columns {
			check(column.ID, fmt.Sprintf("%s/columns/%d/id", path, j))
		}
		for j, index := range table.Indexes {
			check(index.ID, fmt.Sprintf("%s/indexes/%d/id", path, j))
		}
	}
	for i, role := range cfg.Roles {
		check(role.ID, fmt.Sprintf("/roles/%d/id", i))
	}
	for i, field := range cfg.ProfileFields {
		check(field.ID, fmt.Sprintf("/profileFields/%d/id", i))
	}
	return problems
}

// withUsersCheck adds the users-specific semantic check: every signup role is
// a role the block defines.
func withUsersCheck(d Definition) Definition {
	stable := d.Check
	d.Check = func(n model.Node, m ModelView) []Problem {
		problems := stable(n, m)
		var cfg struct {
			Roles       []struct{ Name string }
			SignupRoles []string
		}
		if json.Unmarshal(n.Config, &cfg) != nil {
			return problems
		}
		defined := map[string]bool{}
		for _, r := range cfg.Roles {
			defined[r.Name] = true
		}
		for i, name := range cfg.SignupRoles {
			if !defined[name] {
				problems = append(problems, Problem{NodeID: n.ID, Message: fmt.Sprintf("Signup role %q at /signupRoles/%d is not one of the block's roles.", name, i)})
			}
		}
		return problems
	}
	return d
}
