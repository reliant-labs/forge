package cluster

import (
	"context"
	"encoding/json"
	"fmt"
)

// livePoolers discovers the optional CRD first. Missing CNPG is an empty
// inventory, but permission and transport failures must never release names.
func livePoolers(ctx context.Context, kctx string) ([]liveChartObject, error) {
	out, err := runChartJSON(ctx, kctx, []string{"get", "customresourcedefinition", "poolers.postgresql.cnpg.io", "--ignore-not-found", "-o", "json"}, nil)
	if err != nil {
		return nil, fmt.Errorf("discover Pooler CRD: %w", err)
	}
	if len(out) == 0 {
		return nil, nil
	}
	out, err = runChartJSON(ctx, kctx, []string{"get", "poolers.postgresql.cnpg.io", "-A", "-o", "json"}, nil)
	if err != nil {
		return nil, fmt.Errorf("list Poolers: %w", err)
	}
	var list struct {
		Items []liveChartObject `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parse Poolers: %w", err)
	}
	return list.Items, nil
}

// A removed Pooler is pruned after a healthy rollout. Until it AND its
// controller-owned identities disappear, no apply may take those names over.
// This also protects leftovers while Kubernetes garbage collection is pending.
func guardLivePoolerNames(ctx context.Context, kctx, rendered string) error {
	desired, _ := refsOfStream(rendered)
	uses := func(ns, name string) bool {
		return desired.has("Deployment", ns, name) || desired.has("Service", ns, name) || desired.has("ServiceAccount", ns, name)
	}
	poolers, err := livePoolers(ctx, kctx)
	if err != nil {
		return err
	}
	for _, p := range poolers {
		if uses(p.Metadata.Namespace, p.Metadata.Name) {
			return fmt.Errorf("name %s/%s is reserved by a live Pooler; remove pooling in a separate deploy and wait for its identities to disappear before reusing it", p.Metadata.Namespace, p.Metadata.Name)
		}
	}
	out, err := runChartJSON(ctx, kctx, []string{"get", "services,serviceaccounts,deployments.apps", "-A", "-o", "json"}, nil)
	if err != nil {
		return fmt.Errorf("list Pooler identities: %w", err)
	}
	var list struct {
		Items []liveChartObject `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return err
	}
	for _, o := range list.Items {
		if !uses(o.Metadata.Namespace, o.Metadata.Name) {
			continue
		}
		for _, raw := range o.Metadata.OwnerReferences {
			var ref struct{ APIVersion, Kind string }
			if err := json.Unmarshal(raw, &ref); err != nil {
				return err
			}
			if ref.Kind == "Pooler" && apiGroup(ref.APIVersion) == "postgresql.cnpg.io" {
				return fmt.Errorf("name %s/%s is still reserved by a Pooler-owned %s; wait for garbage collection before reusing it", o.Metadata.Namespace, o.Metadata.Name, o.Kind)
			}
		}
	}
	return nil
}
