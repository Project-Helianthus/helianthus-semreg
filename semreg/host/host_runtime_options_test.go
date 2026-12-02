package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

func TestOpenForwardsTrustedRuntimeOptions(t *testing.T) {
	ctx := context.Background()
	t.Run("default", func(t *testing.T) {
		site, err := Open(ctx, Config{StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if err := site.Close(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("supplied options stay outside JSON", func(t *testing.T) {
		cfg := Config{StateDir: t.TempDir(), StartupBudget: time.Minute, RetainedObservationCapacity: 80}
		raw, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var decoded Config
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.StartupBudget != 0 || decoded.RetainedObservationCapacity != 0 {
			t.Fatal("typed runtime options entered host JSON")
		}
		site, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := site.Close(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("runtime owns startup validation", func(t *testing.T) {
		site, err := Open(ctx, Config{StateDir: t.TempDir(), StartupBudget: -time.Second})
		if site != nil {
			_ = site.Close(ctx)
		}
		if !errors.Is(err, life.ErrInvalidConfig) || !strings.Contains(err.Error(), "startup budget") {
			t.Fatalf("startup budget result: %v", err)
		}
	})
	t.Run("runtime owns capacity validation", func(t *testing.T) {
		site, err := Open(ctx, Config{StateDir: t.TempDir(), RetainedObservationCapacity: -1})
		if site != nil {
			_ = site.Close(ctx)
		}
		if err == nil || !strings.Contains(err.Error(), "retained observation capacity") {
			t.Fatalf("retained observation reservation result: %v", err)
		}
	})
}
