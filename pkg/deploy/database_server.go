package deploy

// DatabaseServerSettings is how a database's instances run on a cluster you
// run.
type DatabaseServerSettings struct {
	Placement *DatabasePlacement `json:"placement,omitempty"`
}

func (s DatabaseServerSettings) apply(ctx *Context) {
	if s.Placement != nil {
		ctx.DatabasePlacement = s.Placement
	}
}
