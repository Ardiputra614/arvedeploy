package api

import (
	"path/filepath"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/serverbackup"
)

// backupStatusFile is written by the daily backup (root) in the data folder.
const backupStatusFile = "backup-status.json"

// backupNotifications warns the owner when the daily backup failed, has not
// run for more than a day, or could not be restored.
func (s *Server) backupNotifications(now time.Time) []models.Notification {
	st, err := serverbackup.LoadStatus(filepath.Join(s.Cfg.DataDir, backupStatusFile))
	if err != nil {
		s.Logger.Warn("backup status unreadable", "error", err)
		return nil
	}
	var out []models.Notification
	for _, p := range st.Problems(now) {
		out = append(out, models.Notification{ID: p.ID, Severity: "critical", Title: p.Title, Message: p.Message, CreatedAt: p.At})
	}
	return out
}
