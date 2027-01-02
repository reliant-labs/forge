// Proves the DOM is still absent from this package's typecheck.
//
// tsconfig.json loads no DOM lib, but a dependency's types can pull it back in
// (`/// <reference lib="dom" />`), and then browser-only code would compile
// here unnoticed. Each line below is an error only while its name is
// undeclared, so the typecheck fails ("Unused '@ts-expect-error' directive")
// the moment one appears. Nothing imports this file.

// @ts-expect-error window is not portable
export type Window = typeof window;
// @ts-expect-error document is not portable
export type Document = typeof document;
// @ts-expect-error location is not portable
export type Location = typeof location;
// @ts-expect-error indexedDB is not portable
export type IndexedDB = typeof indexedDB;
