// Run from a provisioned generated frontend: node <this-file> <frontend-dir>.
// This is a candidate experiment, not a Metro config installer.
const assert = require('node:assert/strict');
const path = require('node:path');
const { createRequire } = require('node:module');
const app = path.resolve(process.argv[2]);
process.chdir(app);
const req = createRequire(path.join(app, 'package.json'));
const config = req('./metro.config.js');

// A failed .js resolution from application code must still retry .ts.
class FailedToResolvePathError extends Error {}
const seen = [];
const context = {
  originModulePath: path.join(app, 'src/index.ts'),
  resolveRequest(_ctx, name) {
    seen.push(name);
    if (name === './thing.js') throw new FailedToResolvePathError();
    return { type: 'sourceFile', filePath: path.join(app, name) };
  },
};
const result = config.resolver.resolveRequest(context, './thing.js', 'ios');
assert.deepEqual(seen, ['./thing.js', './thing.ts']);
assert.equal(result.filePath, path.join(app, 'thing.ts'));

// The dev-log middleware intercepts its endpoint and delegates other routes.
let delegated = false;
const middleware = config.server.enhanceMiddleware(() => { delegated = true; }, {});
middleware({ url: '/other' }, {}, () => {});
assert.equal(delegated, true);
let status;
const res = { setHeader() {}, end() { status = this.statusCode; } };
middleware({ url: '/__forge/log', method: 'GET' }, res, () => {});
assert.equal(status, 405);

// The actual wrapper replaces transformerPath. Do not claim composition for
// authored transformers: a future installer must reject or explicitly compose.
const { withUniwindConfig } = req('uniwind/metro');
const base = req('expo/metro-config').getDefaultConfig(app);
const custom = path.join(app, 'authored-transformer.cjs');
base.transformerPath = custom;
const wrapped = withUniwindConfig(base, { cssEntryFile: './styles/forge-native-candidate/global.css' });
assert.notEqual(wrapped.transformerPath, custom);
console.log('Forge resolver and middleware preserved; authored transformer replaced (integration must reject or compose)');
