package generator

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// nativeCandidate is intentionally unreachable from public scaffolding. Its
// source is also used by the experiment's TypeScript tests, avoiding a second
// component copy. Certification and a compatibility decision precede rollout.
//
//go:embed nativecandidate/src/components/*.tsx nativecandidate/src/components/*.ts nativecandidate/src/tokens.ts nativecandidate/styles/global.css
var nativeCandidate embed.FS

// installNativeCandidate installs only missing owned files. frontendDir is the
// real Expo frontend; workspaceRoot is empty for standalone and otherwise the
// project root. It does not alter Metro, manifests, entrypoints or existing UI.
// The caller must explicitly wire dependencies and Metro before using it.
func installNativeCandidate(frontendDir, workspaceRoot string) error {
	sourceDir := filepath.Join(frontendDir, "src", "forge-native-candidate")
	if workspaceRoot != "" {
		sourceDir = filepath.Join(workspaceRoot, "packages", "ui-native", "src", "forge-native-candidate")
	}
	entries, err := fs.ReadDir(nativeCandidate, "nativecandidate/src/components")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if err := writeNativeCandidateFile(filepath.Join(sourceDir, "components", name), "nativecandidate/src/components/"+name, ""); err != nil {
			return err
		}
	}
	if err := writeNativeCandidateFile(filepath.Join(sourceDir, "tokens.ts"), "nativecandidate/src/tokens.ts", ""); err != nil {
		return err
	}
	stylesDir := filepath.Join(frontendDir, "styles", "forge-native-candidate")
	rel, err := filepath.Rel(stylesDir, sourceDir)
	if err != nil {
		return err
	}
	if err := writeNativeCandidateFile(filepath.Join(stylesDir, "global.css"), "nativecandidate/styles/global.css", filepath.ToSlash(rel)); err != nil {
		return err
	}
	exampleDir := filepath.Join(frontendDir, "src", "forge-native-candidate-example")
	importPath, err := filepath.Rel(exampleDir, filepath.Join(sourceDir, "components"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(exampleDir, 0o755); err != nil {
		return err
	}
	return writeIfMissing(filepath.Join(exampleDir, "example.tsx"), strings.ReplaceAll(nativeCandidateExample, "COMPONENTS", filepath.ToSlash(importPath)))
}

const nativeCandidateExample = `import React from "react";
import { View } from "react-native";
import Button from "COMPONENTS/button";
import Input from "COMPONENTS/input";
import { showConfirmationDialog } from "COMPONENTS/confirmation-dialog";

export default function Example() {
  return <View><Input label="Name" placeholder="Enter name" /><Button onPress={() => showConfirmationDialog({ title: "Confirm?", confirmLabel: "Confirm", cancelLabel: "Cancel", onConfirm: () => {} })}>Continue</Button></View>;
}
`

func writeNativeCandidateFile(dest, source, cssSource string) error {
	content, err := nativeCandidate.ReadFile(source)
	if err != nil {
		return fmt.Errorf("read native candidate %s: %w", source, err)
	}
	if cssSource != "" {
		content = []byte(strings.Replace(string(content), "@source '../src';", "@source '"+cssSource+"';", 1))
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return writeIfMissing(dest, string(content))
}
