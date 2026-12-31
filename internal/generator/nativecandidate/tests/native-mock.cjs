const React = require('react');
const component = name => React.forwardRef((props, ref) => React.createElement(name, { ...props, ref }, props.children));
module.exports = { Pressable: component('Pressable'), Text: component('Text'), TextInput: component('TextInput'), View: component('View'), ActivityIndicator: component('ActivityIndicator'), useColorScheme: () => global.__scheme || 'light', Alert: { alert: jest.fn() } };
