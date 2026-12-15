# How the fixtures were made

Real build outputs, so the tests check this package against the platforms' own
tools rather than against what we think the formats say.

## apple/

Xcode 15.4, on an arm64 Mac, in /tmp/shopfx (the prefix maps keep the build
machine's paths out of the DWARF; the files read `/src/main.swift`):

```bash
F="-g -O -module-name Shop -module-cache-path /tmp/shopfx/mc -debug-prefix-map /tmp/shopfx=/src -debug-prefix-map /private/tmp/shopfx=/src"
xcrun swiftc $F -target arm64-apple-macos13  -c main.swift -o main.o
xcrun swiftc $F -target x86_64-apple-macos13 -c main.swift -o main_x86.o
xcrun swiftc -target arm64-apple-macos13 main.o -o Shop
xcrun swiftc -target x86_64-apple-macos13 main_x86.o -o Shop_x86
lipo -create Shop Shop_x86 -output ShopFat && xcrun dsymutil ShopFat -o ShopFat.dSYM
cp ShopFat.dSYM/Contents/Resources/DWARF/ShopFat ../apple/Shop

xcrun clang -gdwarf-4 -O2 -fdebug-prefix-map=/tmp/shopfx=/src -fdebug-prefix-map=/private/tmp/shopfx=/src \
  -target arm64-apple-macos13 -c util.c -o util.o
xcrun clang -target arm64-apple-macos13 util.o -o Avg && xcrun dsymutil Avg -o Avg.dSYM
cp Avg.dSYM/Contents/Resources/DWARF/Avg ../apple/Avg
```

Running `./Shop` and `./Avg` traps; the offsets in the tests are the frames of
the crash reports macOS wrote (`~/Library/Logs/DiagnosticReports/*.ips`), and
the expected frames are `atos -o <DWARF file> -arch arm64 -l 0x100000000 -i
<address - 1>` for each.

## android/

R8 8.5.35 (`com.android.tools:r8` from maven.google.com) in
`maven:3.9-eclipse-temurin-21`, with `android/run.sh` and `android/rules.pro`:
`inline/` is R8 inlining everything into `Store.main` (rules keep only
`Store.main`); `obfuscated/` keeps the classes with `allowobfuscation` and calls
them from a kept `Main`. `stack.txt` is the R8 output's own crash, and
`retraced.txt` is `com.android.tools.r8.retrace.Retrace mapping.txt stack.txt`.

## js/

```bash
npx esbuild@0.24.0 js/src/main.ts --bundle --minify --sourcemap --outfile=index.android.bundle --platform=node
node index.android.bundle                       # stack_v8.txt
node --enable-source-maps index.android.bundle  # stack_node_symbolicated.txt
```
