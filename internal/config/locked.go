package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
)

// LoadLocked reads the file of locked settings. No file name is no locked setting. A fault of the file is told
// without any of its contents, because it can hold secrets.
func LoadLocked(path string) (publish.Locked, error) {
	if path == "" {
		return publish.Locked{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("config: the file of locked settings cannot be read")
	}
	var out publish.Locked
	if json.Unmarshal(b, &out) != nil || out == nil {
		return nil, errors.New("config: the file of locked settings is not a JSON object")
	}
	for name := range out {
		if !settingName.MatchString(name) {
			return nil, errors.New("config: the file of locked settings holds a key that is not a setting's name")
		}
	}
	return out, nil
}

// CheckLocked validates the locked values as a write would, for every setting that is declared by now: Odin's own,
// which own holds, and what other products declared before. A name nobody declared yet is checked when it is
// published.
func CheckLocked(ctx context.Context, st *store.Store, locked publish.Locked, own domain.Declaration) error {
	if len(locked) == 0 {
		return nil
	}
	rows, err := st.Values(ctx)
	if err != nil {
		return err
	}
	products, err := st.Products(ctx)
	if err != nil {
		return err
	}
	all := []domain.Declaration{own}
	for _, p := range products {
		if p == own.Product {
			continue
		}
		d := domain.Declaration{Product: p}
		if d.Settings, err = st.Definitions(ctx, p); err != nil {
			return err
		}
		if d.Constraints, err = st.Constraints(ctx, p); err != nil {
			return err
		}
		all = append(all, d)
	}
	for _, d := range all {
		values := map[string]json.RawMessage{}
		for _, def := range d.Settings {
			values[def.Name] = def.Default
			if r, ok := rows[def.Name]; ok {
				values[def.Name] = json.RawMessage(r.Value)
			}
		}
		if err := checkValues(d, locked, values); err != nil {
			return err
		}
	}
	return nil
}

// checkValues validates what is locked of one product, and its constraints with the locked values in place.
func checkValues(d domain.Declaration, locked publish.Locked, values map[string]json.RawMessage) error {
	names := make([]string, 0, len(d.Settings))
	defs := map[string]domain.Def{}
	for _, def := range d.Settings {
		if _, ok := locked[def.Name]; ok {
			names = append(names, def.Name)
			defs[def.Name] = def
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if err := domain.Validate(defs[n], locked[n]); err != nil {
			return fmt.Errorf("config: the locked value of %s is wrong: %w", n, err)
		}
		values[n] = locked[n]
	}
	// Only a constraint the file has a part in is the file's fault.
	for _, c := range d.Constraints {
		for _, n := range c.Names {
			if _, ok := locked[n]; ok {
				if err := domain.CheckConstraints([]domain.Constraint{c}, values); err != nil {
					return fmt.Errorf("config: the locked value of %s breaks %s: %w", n, c.Kind, err)
				}
				break
			}
		}
	}
	return nil
}
