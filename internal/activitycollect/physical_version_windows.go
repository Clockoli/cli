package activitycollect

import "github.com/Clockoli/cli/pkg/ai"

func PhysicalFileVersion(path string) (string, bool) { return ai.ClockoliWindowsFileVersion(path) }
