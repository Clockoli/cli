package ai

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLocalActivityAdapterJSONCannotExposeNativeIdentity(t *testing.T) {
	read := LocalActivityRead{
		Records: []LocalActivityRecord{{
			SessionID: "synthetic-native-session",
			TurnID:    "synthetic-native-turn",
			NativeKey: "synthetic-native-message",
			OwnerID:   "synthetic-native-owner",
			Kind:      "message",
		}},
		Cursor: ClockoliJSONLCursor{SourceID: "synthetic-native-file-identity"},
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "synthetic-native-") {
		t.Fatal("transient native identity serialized from adapter")
	}
}
