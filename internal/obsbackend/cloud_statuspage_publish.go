package obsbackend

// What a status page shows, and the writes that change it in public:
// publishing a drafted update and hiding a published one, over the control
// plane's StatusService (control-plane proto/services/status/v1/status.proto,
// "WHO MAY DO WHAT"). A person in a browser session of the console may make
// these, and so may a personal access token that person created in the web app
// with status:publish. Every other credential is refused: a CLI login with
// ReasonCLILoginNotAllowed, and anything else with
// ReasonConsoleSessionRequired or scope_missing. Making the whole page public
// or private is a browser session's alone and is not called here.

import (
	"context"
	"strconv"
)

const (
	procGetStatusPage       = "controlplane.v1.StatusService/GetStatusPage"
	procPublishStatusUpdate = "controlplane.v1.StatusService/PublishStatusUpdate"
	procHideStatusUpdate    = "controlplane.v1.StatusService/HideStatusUpdate"

	// ReasonCLILoginNotAllowed is the control plane's refusal of a
	// procedure no CLI login may call, publishing a status update among
	// them.
	ReasonCLILoginNotAllowed = "cli_login_not_allowed"

	visibilityEnumPrefix = "STATUS_PAGE_VISIBILITY_"
)

// The cloud backend is the one StatusPagePublisher.
var _ StatusPagePublisher = Cloud{}

// StatusPageView is an env's declared status page as it is now.
type StatusPageView struct {
	Title      string
	Components []StatusPageViewComponent
	// Visibility is private or public; "" when the control plane did not
	// say.
	Visibility string
	// URL is the page's public address, "" until it has one, and
	// CustomHostnames the custom domains serving it.
	URL             string
	CustomHostnames []string
	// PublishingAvailable is false when this control plane no longer writes
	// the env's public page.
	PublishingAvailable bool
	// CanPublish reports whether the credential that read this may publish
	// an update here.
	CanPublish bool
}

// StatusPageViewComponent is a declared component, by id and shown name.
type StatusPageViewComponent struct {
	ID, Name string
}

// StatusUpdateRef names one update of an incident or of a maintenance window,
// at the revision the caller read.
type StatusUpdateRef struct {
	// Exactly one of IncidentID and MaintenanceID is set.
	IncidentID, MaintenanceID string
	UpdateID                  string
	// ExpectedRevision is the incident's or window's revision the caller
	// read.
	ExpectedRevision int64
}

// StatusChangeResult is the incident or the window after a publish or a hide:
// the one the StatusUpdateRef named, the other zero.
type StatusChangeResult struct {
	Incident    StatusIncident
	Maintenance StatusMaintenance
}

// GetStatusPage implements StatusService.GetStatusPage: the page's title,
// components and publication. Its incidents and windows are read by the list
// procedures.
func (c Cloud) GetStatusPage(ctx context.Context) (StatusPageView, error) {
	in := struct {
		EnvironmentID string `json:"environmentId"`
	}{c.EnvID}
	var out struct {
		Title      string `json:"title"`
		Components []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"components"`
		CanPublish  bool `json:"canPublish"`
		Publication struct {
			Visibility          string   `json:"visibility"`
			URL                 string   `json:"url"`
			CustomHostnames     []string `json:"customHostnames"`
			PublishingAvailable bool     `json:"publishingAvailable"`
		} `json:"publication"`
	}
	if err := c.callStatusOf(ctx, "page", procGetStatusPage, in, &out); err != nil {
		return StatusPageView{}, err
	}
	p := out.Publication
	view := StatusPageView{
		Title: out.Title, CanPublish: out.CanPublish,
		Visibility: statusEnumWord(visibilityEnumPrefix, p.Visibility, []string{"private", "public"}),
		URL:        p.URL, CustomHostnames: p.CustomHostnames, PublishingAvailable: p.PublishingAvailable,
	}
	for _, comp := range out.Components {
		view.Components = append(view.Components, StatusPageViewComponent{ID: comp.ID, Name: comp.Name})
	}
	return view, nil
}

// wireStatusUpdateRef is a StatusUpdateRef as the requests spell it.
type wireStatusUpdateRef struct {
	IncidentID       string `json:"incidentId,omitempty"`
	MaintenanceID    string `json:"maintenanceId,omitempty"`
	ExpectedRevision string `json:"expectedRevision"`
	UpdateID         string `json:"updateId"`
}

func (r StatusUpdateRef) wire() wireStatusUpdateRef {
	return wireStatusUpdateRef{
		IncidentID: r.IncidentID, MaintenanceID: r.MaintenanceID,
		ExpectedRevision: strconv.FormatInt(r.ExpectedRevision, 10), UpdateID: r.UpdateID,
	}
}

// PublishStatusUpdate implements StatusService.PublishStatusUpdate, publishing
// the draft as written: forge never sends a text of its own, so what is
// published is what was read at ExpectedRevision.
func (c Cloud) PublishStatusUpdate(ctx context.Context, ref StatusUpdateRef) (StatusChangeResult, error) {
	return c.changeStatusUpdate(ctx, ref, procPublishStatusUpdate, ref.wire())
}

// HideStatusUpdate implements StatusService.HideStatusUpdate: the published
// update leaves the page, and the ledger keeps it with reason.
func (c Cloud) HideStatusUpdate(ctx context.Context, ref StatusUpdateRef, reason string) (StatusChangeResult, error) {
	return c.changeStatusUpdate(ctx, ref, procHideStatusUpdate, struct {
		wireStatusUpdateRef
		Reason string `json:"reason"`
	}{ref.wire(), reason})
}

func (c Cloud) changeStatusUpdate(ctx context.Context, ref StatusUpdateRef, procedure string, in any) (StatusChangeResult, error) {
	subject := "incident"
	if ref.MaintenanceID != "" {
		subject = statusMaintenanceSubject
	}
	var out struct {
		Incident    wireStatusIncident    `json:"incident"`
		Maintenance wireStatusMaintenance `json:"maintenance"`
	}
	if err := c.callStatusOf(ctx, subject, procedure, in, &out); err != nil {
		return StatusChangeResult{}, err
	}
	if ref.MaintenanceID != "" {
		return StatusChangeResult{Maintenance: out.Maintenance.maintenance()}, nil
	}
	return StatusChangeResult{Incident: out.Incident.incident()}, nil
}
