package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/perlsaiyan/abacura/abacura-go/internal/mud"
	"github.com/perlsaiyan/abacura/abacura-go/internal/storage"
)

func TestZoneTelemetryTrackerMultiZonePersistenceAndBankGuard(t *testing.T) {
	store, err := storage.Open(":memory:", 1000)
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	defer store.Close()

	tr := NewZoneTelemetryTracker(store)
	t0 := time.Now().Add(-2 * time.Minute)

	// 1. Pif enters Catalaunia and kills 2 mobs over 30s (+1.2M XP, +15k gold).
	tr.OnVitals(mud.GenericVitals{Name: "Pif", AreaName: "Catalaunia", RoomName: "On the Catalaunian Fields", XP: 1000000, Gold: 50000}, t0)
	tr.OnLine("A huskarl is dead!  R.I.P.", t0.Add(10*time.Second))
	tr.OnVitals(mud.GenericVitals{Name: "Pif", AreaName: "Catalaunia", RoomName: "On the Catalaunian Fields", XP: 1600000, Gold: 58000}, t0.Add(15*time.Second))
	tr.OnLine("A pikeman is dead!  R.I.P.", t0.Add(25*time.Second))
	tr.OnVitals(mud.GenericVitals{Name: "Pif", AreaName: "Catalaunia", RoomName: "On the Catalaunian Fields", XP: 2200000, Gold: 65000}, t0.Add(30*time.Second))

	// 2. Pif visits Midgaard Bank and withdraws 1,000,000 gold — must NOT count as earned gold!
	tr.OnVitals(mud.GenericVitals{Name: "Pif", AreaName: "Midgaard City", RoomName: "The Bank of Midgaard", XP: 2200000, Gold: 1065000}, t0.Add(40*time.Second))

	// 3. Switch to Krug in Mortal Residences — must NOT create a bogus XP delta from char switch!
	tr.OnVitals(mud.GenericVitals{Name: "Krug", AreaName: "Mortal Residences", RoomName: "The Crafting Room", XP: 50000000, Gold: 10000}, t0.Add(50*time.Second))
	tr.OnVitals(mud.GenericVitals{Name: "Krug", AreaName: "Mortal Residences", RoomName: "The Crafting Room", XP: 50250000, Gold: 10000}, t0.Add(80*time.Second))

	tr.Flush(t0.Add(85 * time.Second))

	rows, err := store.QueryZoneTelemetry("Pif", 0)
	if err != nil {
		t.Fatalf("QueryZoneTelemetry: %v", err)
	}
	var cata *storage.ZoneTelemetryRow
	for i := range rows {
		if rows[i].Area == "Catalaunia" {
			cata = &rows[i]
		}
		if rows[i].Area == "Midgaard City" && rows[i].GoldGained != 0 {
			t.Fatalf("bank withdrawal should not be counted as earned gold, got %d", rows[i].GoldGained)
		}
	}
	if cata == nil {
		t.Fatalf("expected Catalaunia row in SQLite, got %+v", rows)
	}
	if cata.XPGained != 1200000 || cata.GoldGained != 15000 || cata.Kills != 2 {
		t.Fatalf("unexpected Catalaunia stats: %+v", *cata)
	}

	krugRows, err := store.QueryZoneTelemetry("Krug", 0)
	if err != nil || len(krugRows) != 1 || krugRows[0].XPGained != 250000 {
		t.Fatalf("unexpected Krug stats (should not include char-switch XP jump): err=%v rows=%+v", err, krugRows)
	}

	report := tr.FormatReport("all")
	for _, want := range []string{"Catalaunia", "1.2M", "Mortal Residences", "250.0k"} {
		if !strings.Contains(report, want) {
			t.Errorf("report missing %q:\n%s", want, report)
		}
	}
}
