package activitycollect

import (
	"os"
	"testing"

	"github.com/Clockoli/cli/internal/testfs"
)

func TestMain(m *testing.M) { os.Exit(testfs.Run(m)) }
