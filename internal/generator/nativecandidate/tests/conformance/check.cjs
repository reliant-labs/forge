// Inspect Uniwind's native output at the Metro worker boundary. This is a
// version-pinned conformance probe, not a general className validator.
const assert = require('node:assert/strict');
const path = require('node:path');
const os = require('node:os');
const fs = require('node:fs');
const vm = require('node:vm');
const { getDefaultConfig } = require('expo/metro-config');
const { withUniwindConfig } = require('uniwind/metro');

assert.equal(require('uniwind/package.json').version, '1.14.1');
const root = path.resolve(__dirname, '../..');
process.chdir(root);
const css = 'tests/conformance/probe.css';
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'forge-uniwind-proof-'));
const config = withUniwindConfig(getDefaultConfig(root), { cssEntryFile: css, dtsFile: path.join(temp, 'uniwind-types.d.ts') });
// Use the transformer path returned by the public wrapper, not a private import.
// Intercept the downstream worker to inspect pre-Babel JS. The native CSS
// compiler is the same for Expo and non-Expo; this avoids Expo worker wrapping.
config.transformer.uniwind.isExpoProject = false;
let generated;
const worker = require('metro-transform-worker');
worker.transform = async (_config, _root, _file, data) => {
  generated = data.toString();
  return { output: [{ data: {} }] };
};
const transformer = require(config.transformerPath);

async function check(platform) {
  generated = undefined;
  await transformer.transform(config.transformer, root, css, Buffer.alloc(0), {
    type: 'module', platform, dev: false,
  });
  assert.ok(generated, 'Metro must pass generated native JS to its worker');
  let result;
  vm.runInNewContext(generated, {
    require(name) {
      assert.equal(name, 'uniwind');
      return { Uniwind: { __reinit(init) { result = init({ colorScheme: 'light' }); } } };
    },
  });
  assert.ok(result?.stylesheet && result.vars, 'expected Uniwind.__reinit stylesheet and vars');
  const { stylesheet, vars } = result;
  function rule(name) {
    assert.equal(stylesheet[name]?.length, 1, `${name}: expected one emitted rule`);
    return stylesheet[name][0];
  }
  function property(entry, name) {
    const pair = entry.entries.find(([key]) => key === name);
    assert.ok(pair, `expected RN property ${name}`);
    return pair[1](vars);
  }
  const base = rule('bg-primary');
  assert.equal(base.matches({}, {}, {}, {}, vars), true);
  assert.equal(property(base, 'backgroundColor'), '#2563eb');
  for (const [name, state] of [['active:bg-primary', 'isPressed'], ['disabled:bg-primary', 'isDisabled']]) {
    const entry = rule(name);
    assert.equal(property(entry, 'backgroundColor'), '#2563eb');
    assert.equal(entry.matches({}, {}, {}, { [state]: true }, vars), true, `${name} enabled`);
    assert.equal(entry.matches({}, {}, {}, { [state]: false }, vars), false, `${name} disabled`);
  }
  assert.equal(stylesheet['bg-primray'], undefined, 'unknown utility must not be mistaken for output');
  assert.equal(stylesheet['aria-disabled:bg-primary'], undefined, 'unsupported selector must not be mistaken for output');
  const partial = rule('forge-probe');
  assert.equal(property(partial, 'opacity'), 0.5);
  assert.equal(partial.entries.some(([name]) => name === 'backgroundColor'), false,
    'a surviving base rule does not imply its nested aria effect survived');
  console.log(`${platform}: base, active and disabled RN effects pass; typo, aria and partial-effect negatives confirmed`);
}
(async () => { for (const platform of ['ios', 'android']) await check(platform); })()
  .catch(error => { console.error(error); process.exitCode = 1; })
  .finally(() => fs.rmSync(temp, { recursive: true, force: true }));
