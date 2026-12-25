package cli

import (
	"bytes"
	"context"
	"testing"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/engine"
	"github.com/JhnFrankz/upp/internal/output"
	"github.com/JhnFrankz/upp/internal/security"
)

func TestExecutePlannedUpdate_NoUpdateMapsToStatusCurrent(t *testing.T) {
	fake := &fakeUpdateAdapter{
		name:   "winget",
		trust:  security.TrustOfficial,
		result: adapters.Result{Success: true, NoUpdate: true, Before: "1.8.2311", After: "1.8.2311"},
	}
	planned := engine.PlannedUpdate{
		ToolID:         "winget",
		ToolName:       "Windows Package Manager",
		Trust:          security.TrustOfficial,
		CurrentVersion: "1.8.2311",
		LatestVersion:  "1.8.2311",
	}
	sess := &UpdateSession{
		Ctx:         context.Background(),
		GlobalFlags: &GlobalFlags{},
		UpdateFlags: &UpdateFlags{},
		Renderer:    output.NewRenderer(&bytes.Buffer{}, true),
		OSName:      "windows",
	}
	res := sess.ExecutePlannedUpdate(planned, fake, 1, 1)
	if res.Status != output.StatusCurrent {
		t.Errorf("Status = %v, want StatusCurrent for Result{Success: true, NoUpdate: true}", res.Status)
	}
}
