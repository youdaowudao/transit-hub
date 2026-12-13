package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"

	"github.com/kiss-kedaya/chanshui/internal/hub/questions"
)

// The transaction and version gate belong to migrate. No reports, snapshots,
// customized definitions or deleted questions are rewritten.
func upgradeDefaultsV10(ctx context.Context, conn *sql.Conn) error {
	gpt, _ := questions.Preset("gpt_official")
	raw, err := json.Marshal(gpt)
	if err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, "INSERT OR IGNORE INTO hub_questions SELECT user_id,workspace_id,?,?,1 FROM hub_settings", gpt.ID, string(raw)); err != nil {
		return err
	}

	for _, id := range []string{"Q9", "vision"} {
		old, _ := questions.PreviousPreset(id)
		old = questions.Clone(old)
		updated, _ := questions.Preset(id)
		rows, err := conn.QueryContext(ctx, "SELECT user_id,workspace_id,definition_json FROM hub_questions WHERE question_id=?", id)
		if err != nil {
			return err
		}
		type change struct {
			owner      Owner
			definition string
		}
		var changes []change
		for rows.Next() {
			var o Owner
			var saved string
			if err = rows.Scan(&o.UserID, &o.WorkspaceID, &saved); err != nil {
				rows.Close()
				return err
			}
			var def questions.Definition
			if err = json.Unmarshal([]byte(saved), &def); err != nil {
				rows.Close()
				return err
			}
			old.Enabled, old.Order, old.Revision = def.Enabled, def.Order, def.Revision
			if !reflect.DeepEqual(def, old) {
				continue
			}
			updated.Enabled, updated.Order = def.Enabled, def.Order
			target, err := json.Marshal(updated)
			if err != nil {
				rows.Close()
				return err
			}
			changes = append(changes, change{o, string(target)})
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		for _, c := range changes {
			if _, err = conn.ExecContext(ctx, "UPDATE hub_questions SET definition_json=?,revision=revision+1 WHERE user_id=? AND workspace_id=? AND question_id=?", c.definition, c.owner.UserID, c.owner.WorkspaceID, id); err != nil {
				return err
			}
		}
	}
	return nil
}
