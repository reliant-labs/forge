package deploy

// DatabaseBackupSettings is where a database on a cluster you run archives to.
type DatabaseBackupSettings struct {
	Backup *DatabaseBackup `json:"backup,omitempty"`
}

func (s DatabaseBackupSettings) apply(ctx *Context) {
	if s.Backup != nil {
		ctx.DatabaseBackup = s.Backup
	}
}
