// Package rbac evaluates the pinned Argo CD Casbin policy model.
package rbac

import (
	_ "embed"
	"encoding/csv"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/casbin/casbin/v2"
	"github.com/casbin/casbin/v2/model"
	"github.com/gobwas/glob"
)

//go:embed model.conf
var definition string

//go:embed builtin-policy.csv
var builtinPolicy string

func Load(policy, mode string, builtin bool) (*casbin.Enforcer, error) {
	m, err := model.NewModelFromString(definition)
	if err != nil {
		return nil, err
	}
	e, err := casbin.NewEnforcer(m)
	if err != nil {
		return nil, err
	}
	if builtin {
		policy = builtinPolicy + "\n" + policy
	}
	e.AddFunction("globOrRegexMatch", func(args ...any) (any, error) {
		if len(args) != 2 {
			return false, errors.New("invalid RBAC matcher")
		}
		input, pattern := args[0].(string), args[1].(string)
		if mode == "regex" {
			ok, _ := regexp.MatchString(pattern, input)
			return ok, nil
		}
		g, err := glob.Compile(pattern)
		return err == nil && g.Match(input), nil
	})
	for i, line := range strings.Split(policy, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := csv.NewReader(strings.NewReader(line))
		r.TrimLeadingSpace = true
		fields, err := r.Read()
		if err != nil || len(fields) == 0 {
			return nil, fmt.Errorf("invalid RBAC policy at line %d", i+1)
		}
		switch {
		case fields[0] == "p" && len(fields) == 6:
			_, err = e.AddPolicy(fields[1:])
		case fields[0] == "g" && len(fields) == 3:
			_, err = e.AddGroupingPolicy(fields[1:])
		default:
			return nil, fmt.Errorf("invalid RBAC policy at line %d", i+1)
		}
		if err != nil {
			return nil, fmt.Errorf("invalid RBAC policy at line %d", i+1)
		}
	}
	return e, nil
}
