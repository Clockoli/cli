package clockoli

import (
	"errors"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/clockolitime"
	d "github.com/Clockoli/cli/internal/strategyd"
)

// strategyIncrementalCatalog uses the same frozen task alias and display
// projection as retrospective Strategy D. Only KnownMS controls point-in-time
// availability; no repository, URL pattern, or issue kind is a prerequisite.
func strategyIncrementalCatalog(store *activitystore.Store, scope string, snapshot clockolitime.AttributionSnapshot) ([]d.Record, map[string]string, error) {
	records := make([]d.Record, 0, len(snapshot.Records))
	tasks := map[string]string{}
	for _, t := range snapshot.Records {
		id := store.ScopedID("clockoli-time-task", scope, t.TaskKind, t.TaskID)
		key := runPreparationTaskAlias(t.TaskKind + "\x00" + t.TaskID)
		if t.URL != "" {
			key = runPreparationTaskAlias(t.URL)
		}
		if prior := tasks[key]; prior != "" && prior != id {
			return nil, nil, errors.New("ambiguous live task alias")
		}
		tasks[key] = id
		records = append(records, d.Record{Key: key, Title: t.Title, Description: t.WorkDescription,
			Start: t.StartUTC.UnixMilli(), End: t.EndUTC.UnixMilli(), Known: t.KnownMS, Open: t.IsRunning()})
	}
	return records, tasks, nil
}
