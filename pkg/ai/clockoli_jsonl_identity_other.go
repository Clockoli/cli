//go:build !windows

package ai

import (
	"fmt"
	"os"
	"reflect"
)

// Device and inode survive appends, but change on atomic replacement.
// Reflection accommodates the different Stat_t types across non-Windows OSes.
// If the OS exposes no such fields, the prefix hash still detects edits.
func clockoliJSONLFileID(_ *os.File, info os.FileInfo) (string, error) {
	v := reflect.ValueOf(info.Sys())
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return "", nil
	}
	dev, ino := v.FieldByName("Dev"), v.FieldByName("Ino")
	if !dev.IsValid() || !ino.IsValid() {
		return "", nil
	}
	value := func(field reflect.Value) (uint64, bool) {
		switch field.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return uint64(field.Int()), true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return field.Uint(), true
		default:
			return 0, false
		}
	}
	d, okD := value(dev)
	i, okI := value(ino)
	if !okD || !okI {
		return "", nil
	}
	return fmt.Sprintf("%d:%d", d, i), nil
}
