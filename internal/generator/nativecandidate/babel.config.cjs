module.exports = function (api) {
  const test = api.env("test");
  return { presets: test ? [["@babel/preset-env", { targets: { node: "current" } }], ["@babel/preset-react", { runtime: "automatic" }], "@babel/preset-typescript"] : ["babel-preset-expo"] };
};
