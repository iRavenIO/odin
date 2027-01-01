package publish

import (
	"encoding/json"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/product"
)

// ProductsKey is where the entry with the optional products is.
var ProductsKey = cache.Key("odin", "products")

// optional are the settings that say whether an optional product is on, by the product's name.
var optional = switches()

func switches() map[string]string {
	out := map[string]string{}
	for _, p := range product.All() {
		if p.Switch != "" {
			out[p.Name] = p.Switch
		}
	}
	return out
}

// Product is what everybody may know of an optional product.
type Product struct {
	// Enabled is nil when the entry does not say it, which is never the same as false.
	Enabled *bool `json:"enabled"`
}

// SetByDeployment tells whether nobody may write a setting: the deployment locked it, or only the deployment ever sets
// it.
func (p *Publisher) SetByDeployment(name string) bool {
	_, locked := p.Locked[name]
	return locked || ofDeployment(name)
}

// ofDeployment tells whether only the deployment sets a setting. That holds also while it leaves the default, and a
// value that a row holds does not count.
func ofDeployment(name string) bool {
	for _, setting := range optional {
		if setting == name {
			return true
		}
	}
	return false
}

// ReadProducts reads the entry. It answers false when the entry is not whole.
func ReadProducts(entry string) (map[string]Product, bool) {
	var all map[string]Product
	if json.Unmarshal([]byte(entry), &all) != nil {
		return nil, false
	}
	out := map[string]Product{}
	for name := range optional {
		if all[name].Enabled == nil {
			return nil, false
		}
		out[name] = all[name]
	}
	return out, true
}

// products builds the entry, or nothing before every setting of it is declared.
func products(all []Effective) (map[string]Product, error) {
	values := map[string]json.RawMessage{}
	for _, e := range all {
		values[e.Def.Name] = e.Value
	}
	out := map[string]Product{}
	for name, setting := range optional {
		value, ok := values[setting]
		if !ok {
			return nil, nil
		}
		var on bool
		if err := json.Unmarshal(value, &on); err != nil {
			return nil, err
		}
		out[name] = Product{Enabled: &on}
	}
	return out, nil
}
