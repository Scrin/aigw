package memory

import (
	"testing"

	"github.com/Scrin/aigw/internal/config"
	"github.com/Scrin/aigw/internal/store"
	"github.com/Scrin/aigw/internal/store/storetest"
)

func TestConformance(t *testing.T) {
	stores := map[*config.Config]*Store{}
	storetest.Run(t, storetest.Harness{
		New: func(t *testing.T) (store.Driver, *config.Config) {
			cfg := config.Default()
			s := New()
			stores[cfg] = s
			return Driver{Store: s}, cfg
		},
		SetSchemaVersion: func(_ *testing.T, cfg *config.Config, v int) { stores[cfg].SetSchemaVersion(v) },
	})
}
