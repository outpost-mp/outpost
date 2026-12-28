package transfer

import (
	"os"
	"testing"

	"outpost/internal/store"
)

func TestMain(m *testing.M) {
	store.NoFlushInTests()
	os.Exit(m.Run())
}
