package hermesinput

import "context"

// ExplicitForkSQL returns a predicate for Hermes' parent-bound fork markers.
// The alias is a fixed SQL qualifier from the caller, including its dot.
// Legacy schemas without model_config carry no such marker.
func ExplicitForkSQL(ctx context.Context, db Reader, alias string) (string, error) {
	var supported bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name='model_config')`).Scan(&supported); err != nil {
		return "", err
	}
	if !supported {
		return "0", nil
	}
	config, parent := alias+"model_config", alias+"parent_session_id"
	return "CASE WHEN json_valid(" + config + ") AND " + parent + " IS NOT NULL THEN coalesce(" + parent +
		" IN (json_extract(" + config + ",'$._branched_from'),json_extract(" + config +
		",'$._delegate_from'),json_extract(" + config + ",'$._reset_from')),0) ELSE 0 END", nil
}
