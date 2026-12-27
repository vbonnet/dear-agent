package status

import (
	"errors"
	"testing"
)

// TestNextWaypoint_FinalWaypoint pins how navigation treats RETRO. Once BUILD
// completes, complete-phase moves the pointer onto RETRO, so a pending RETRO
// must be reported as the next action; only a completed RETRO is terminal.
func TestNextWaypoint_FinalWaypoint(t *testing.T) {
	tests := map[string]struct {
		current string
		history []WaypointHistory
		want    string
		wantErr error
	}{
		"BUILD completed, pointer still on BUILD": {
			current: WaypointV2Build,
			history: []WaypointHistory{{Name: WaypointV2Build, Status: WaypointStatusV2Completed}},
			want:    WaypointV2Retro,
		},
		"BUILD completed, pointer advanced to RETRO": {
			current: WaypointV2Retro,
			history: []WaypointHistory{{Name: WaypointV2Build, Status: WaypointStatusV2Completed}},
			want:    WaypointV2Retro,
		},
		"RETRO in progress": {
			current: WaypointV2Retro,
			history: []WaypointHistory{
				{Name: WaypointV2Build, Status: WaypointStatusV2Completed},
				{Name: WaypointV2Retro, Status: WaypointStatusV2InProgress},
			},
			want: WaypointV2Retro,
		},
		"RETRO completed": {
			current: WaypointV2Retro,
			history: []WaypointHistory{
				{Name: WaypointV2Build, Status: WaypointStatusV2Completed},
				{Name: WaypointV2Retro, Status: WaypointStatusV2Completed},
			},
			wantErr: ErrFinalWaypoint,
		},
	}

	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			s := &StatusV2{
				SchemaVersion:   SchemaVersion,
				CurrentWaypoint: tc.current,
				WaypointHistory: tc.history,
			}

			got, err := s.NextWaypoint()
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NextWaypoint() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NextWaypoint() unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("NextWaypoint() = %q, want %q", got, tc.want)
			}
		})
	}
}
