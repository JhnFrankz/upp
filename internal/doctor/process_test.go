package doctor

import (
	"os"
	"testing"
)

func TestDefaultProcessAlive(t *testing.T) {
	if defaultProcessAlive(0) {
		t.Error("defaultProcessAlive(0) = true, want false")
	}
	if defaultProcessAlive(-1) {
		t.Error("defaultProcessAlive(-1) = true, want false")
	}
	if !defaultProcessAlive(os.Getpid()) {
		t.Errorf("defaultProcessAlive(self=%d) = false, want true", os.Getpid())
	}
}
