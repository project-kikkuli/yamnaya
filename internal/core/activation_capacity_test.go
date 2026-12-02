package core

import (
	"fmt"
	"strings"
	"testing"
)

func TestNativeActionsReachAnIdleSupervisorWhateverMachineCapacitySays(t *testing.T) {
	for _, reason := range []string{"", "memory pressure", "processor saturated", "filesystem full", "capacity telemetry unavailable"} {
		t.Run(reason, func(t *testing.T) {
			w := newOrgWorld(t)
			_, manager := w.goal(t, "repair importer", "/repo/august")
			for n := range 3 {
				if err := w.core.requestAction(w.board(t), manager.Session, "directive", fmt.Sprint(n), fmt.Sprintf("repair parser %d", n)); err != nil {
					t.Fatal(err)
				}
			}
			w.core.LaunchAdmission = func(NewLaunch) error {
				if reason != "" {
					return &LaunchDeferred{Reason: reason}
				}
				return nil
			}
			var submitted []string
			w.core.BackgroundSend = func(_ Live, text string) error { submitted = append(submitted, text); return nil }
			for range 3 {
				if err := w.core.DispatchActions(w.board(t)); err != nil {
					t.Fatal(err)
				}
			}
			if len(submitted) != 1 || strings.Count(submitted[0], "Yamnaya supervisor action ") != 3 {
				t.Fatalf("running supervisor got %q, want its 3 actions in one turn", submitted)
			}
			actions, err := w.core.Store.Activations()
			if err != nil {
				t.Fatal(err)
			}
			for _, action := range actions {
				if action.State != "sent" || action.Error != "" {
					t.Fatalf("action not delivered: %+v", action)
				}
			}
		})
	}
}
