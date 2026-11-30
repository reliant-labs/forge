package cli

// The credential Secret of a forge.KeyValueStore on forge.OnCluster in an env
// on forge.FileSecrets.
//
// A cluster store's Valkey reads its password from forge-kvs-<name>
// (deploy.KeyValueStoreCredentialSecretName), and every keyValueStoreRef
// reads one of that Secret's five keys. A render is pure, so it cannot mint
// the password: the env supplies the Secret. In a store-backed env the author
// declares forge.key_value_store_secret (ESO syncs it from the store); in an
// env on forge.FileSecrets — a cluster forge creates — the render marks the
// store `password_secret` and adds a hex `generate` entry for it, and this
// file does the rest: the password is minted ONCE into the env's secret file
// (never overwritten, so it is stable across deploys and never rotated by
// accident), and the Secret is rendered from it with
// deploy.KeyValueStoreCredentialSecret, so the URL a client reads and the
// password the store checks can never disagree. It rides the same placement
// sink as every other provider-rendered Secret: kubectl on a direct deploy,
// the Flux sync on a Flux one.

import (
	"context"
	"fmt"
	"sort"

	"github.com/reliant-labs/forge/internal/cluster"
	"github.com/reliant-labs/forge/internal/secrets"
	"github.com/reliant-labs/forge/pkg/deploy"
)

// mintedKeyValueStores is the env's cluster stores whose password forge
// mints (the render's `password_secret`), sorted by name.
func mintedKeyValueStores(e *KCLEntities) []KeyValueStoreEntity {
	if e == nil {
		return nil
	}
	var out []KeyValueStoreEntity
	for _, s := range e.KeyValueStores {
		if s.Runtime == RuntimeCluster && s.PasswordSecret != "" {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// keyValueStorePasswordNames is the secret-file names of the passwords forge
// mints: always generatable, because the store's own pod reads them whether
// or not any workload references the store.
func keyValueStorePasswordNames(e *KCLEntities) []string {
	var out []string
	for _, s := range mintedKeyValueStores(e) {
		out = append(out, s.PasswordSecret)
	}
	return out
}

// ensureKeyValueStorePasswords mints every minted store's password the
// secret file lacks, and returns the provider to read them through (rebuilt
// when anything was written). Only the store passwords are minted here: the
// env's other `generate` entries are `forge env up`'s and `forge secret
// ensure`'s to mint, where a developer sees them.
func ensureKeyValueStorePasswords(envName string, e *KCLEntities, prov secrets.Provider) (secrets.Provider, error) {
	names := keyValueStorePasswordNames(e)
	if len(names) == 0 {
		return prov, nil
	}
	storePath, err := fileSecretStorePath(envName, e)
	if err != nil {
		return nil, err
	}
	generated, err := secrets.EnsureGenerated(storePath, e.SecretProvider.Generate, names, prov.All())
	if err != nil {
		return nil, fmt.Errorf("generate key-value store passwords: %w", err)
	}
	for _, g := range generated {
		fmt.Printf("generated %s (a key-value store's password; stored in %s, never rotated by forge)\n", g, storePath)
	}
	if len(generated) == 0 {
		return prov, nil
	}
	return secretProviderFromEntities(e, projectDirForKCL())
}

// keyValueStoreSecretPlacements renders the credential Secret of every
// minted store into its cluster and namespace, one placement per (cluster,
// namespace). A store on a cluster forge does not create is refused: the
// Secret is plaintext rendered on this machine.
func keyValueStoreSecretPlacements(e *KCLEntities, prov secrets.Provider) ([]secretPlacement, error) {
	type key struct{ cluster, namespace string }
	byPlace := map[key][]map[string]any{}
	var order []key
	for _, s := range mintedKeyValueStores(e) {
		if !isLocalCluster(s.Cluster) {
			return nil, fmt.Errorf("key-value store %q: forge mints its password from the env's forge.FileSecrets, which is for LOCAL clusters only, "+
				"and cluster %q is not one.\n"+
				"  fix: declare `forge.key_value_store_secret(%q, %q, <store>)` in required_secrets (a store-backed env), or run the store on a cluster forge creates",
				s.Name, s.Cluster, s.Name, s.Namespace)
		}
		pw, ok := prov.Resolve(s.PasswordSecret)
		if !ok || pw == "" {
			return nil, fmt.Errorf("key-value store %q: its password %s has no value in the env's secret file.\n"+
				"  fix: forge secret ensure --env <env> (forge mints it), or `forge secret set --env <env> %s`",
				s.Name, s.PasswordSecret, s.PasswordSecret)
		}
		obj, err := deploy.KeyValueStoreCredentialSecret(s.Name, pw, deploy.Context{Namespace: s.Namespace, PartOf: e.Project, Env: e.Env})
		if err != nil {
			return nil, fmt.Errorf("key-value store %q: %w", s.Name, err)
		}
		k := key{s.Cluster, s.Namespace}
		if _, seen := byPlace[k]; !seen {
			order = append(order, k)
		}
		byPlace[k] = append(byPlace[k], obj.Object)
	}
	out := make([]secretPlacement, 0, len(order))
	for _, k := range order {
		mans := byPlace[k]
		stream, err := marshalManifestStream(mans)
		if err != nil {
			return nil, fmt.Errorf("render key-value store secrets: %w", err)
		}
		out = append(out, secretPlacement{cluster: k.cluster, namespace: k.namespace, mans: mans, stream: stream, declared: true})
	}
	return out, nil
}

// applyKeyValueStoreSecretsTo mints the env's store passwords and hands each
// store's credential Secret to target, before the Valkey that reads it rolls
// out. Nothing to do for an env with no minted store.
func applyKeyValueStoreSecretsTo(ctx context.Context, envName string, e *KCLEntities, prov secrets.Provider, dryRun bool, target secretTarget) error {
	if len(mintedKeyValueStores(e)) == 0 {
		return nil
	}
	prov, err := ensureKeyValueStorePasswords(envName, e, prov)
	if err != nil {
		return err
	}
	placements, err := keyValueStoreSecretPlacements(e, prov)
	if err != nil {
		return err
	}
	for _, p := range placements {
		if dryRun {
			fmt.Printf("\n--- Key-value store Secret Manifests for %s/%s (dry-run) ---\n", p.cluster, p.namespace)
			fmt.Println(cluster.RedactSecretValues(p.stream))
			fmt.Println("--- End Secret Manifests ---")
			continue
		}
		if err := target.sink(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// keyValueStoreSecretSupply is the credential Secrets the deploy writes for
// minted stores, as supply for the render-time secret gate: the store's own
// pod mounts its Secret, and a workload's keyValueStoreRef reads it.
func keyValueStoreSecretSupply(e *KCLEntities) []cluster.SecretSupply {
	var out []cluster.SecretSupply
	for _, s := range mintedKeyValueStores(e) {
		out = append(out, cluster.SecretSupply{
			Name:      deploy.KeyValueStoreCredentialSecretName(s.Name),
			Namespace: s.Namespace,
			Kind:      cluster.SupplyGenerated,
		})
	}
	return out
}
