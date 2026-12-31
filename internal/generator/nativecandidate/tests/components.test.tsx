import React from "react";
import { act, create } from "react-test-renderer";
import { Alert } from "react-native";
import Button from "../src/components/button";
import Input from "../src/components/input";
import { showConfirmationDialog } from "../src/components/confirmation-dialog";

(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true;
function render(element: React.ReactElement) { let tree: ReturnType<typeof create>; act(() => { tree = create(element); }); return tree!; }
afterEach(() => { (globalThis as any).__scheme = undefined; jest.clearAllMocks(); });

test("button preserves props and enforces actual disabled/busy state with press feedback", () => {
  const onPress = jest.fn();
  const tree = render(<Button onPress={onPress} accessibilityLabel="Save record" accessibilityState={{ selected: true, disabled: false, busy: false }} isLoading>Save</Button>);
  const button = tree.root.findByType("Pressable" as any);
  expect(button.props).toMatchObject({ accessibilityLabel: "Save record", accessibilityRole: "button", disabled: true, accessibilityState: { selected: true, disabled: true, busy: true }, onPress });
  expect(button.props.style({ pressed: true })).toContainEqual({ opacity: 0.5 });
  expect(button.props.style({ pressed: true })).not.toContainEqual({ opacity: 0.7 });
  const enabled = render(<Button>Save</Button>).root.findByType("Pressable" as any);
  expect(enabled.props.style({ pressed: true })).toContainEqual({ opacity: 0.7 });
});

test("input retains label, caller props, theme placeholder and scales without fixed height", () => {
  (globalThis as any).__scheme = "dark";
  const onChangeText = jest.fn();
  const tree = render(<Input label="Name" required errorText="Required" value="Joe" onChangeText={onChangeText} editable={false} accessibilityState={{ selected: true, disabled: false }} />);
  const input = tree.root.findByType("TextInput" as any);
  expect(input.props).toMatchObject({ accessibilityLabel: "Name", placeholderTextColor: "#9ca3af", editable: false, value: "Joe", onChangeText, accessibilityState: { selected: true, disabled: true } });
  expect(input.props.className).toContain("min-h-11");
  expect(tree.root.findAllByType("Text" as any).some(node => node.props.children === "Required")).toBe(true);
  const overridden = render(<Input label="Name" accessibilityLabel="Custom" placeholderTextColor="pink" />).root.findByType("TextInput" as any);
  expect(overridden.props).toMatchObject({ accessibilityLabel: "Custom", placeholderTextColor: "pink" });
});

test("platform confirmation resolves confirm or cancel only once including dismissal", () => {
  const onConfirm = jest.fn(); const onCancel = jest.fn();
  showConfirmationDialog({ title: "Delete?", message: "Cannot undo", confirmLabel: "Delete", cancelLabel: "Cancel", destructive: true, onConfirm, onCancel });
  const [title, message, buttons, options] = (Alert.alert as jest.Mock).mock.calls[0];
  expect([title, message]).toEqual(["Delete?", "Cannot undo"]);
  expect(buttons.map((b: any) => [b.text, b.style])).toEqual([["Cancel", "cancel"], ["Delete", "destructive"]]);
  buttons[1].onPress(); options.onDismiss(); buttons[0].onPress();
  expect(onConfirm).toHaveBeenCalledTimes(1); expect(onCancel).not.toHaveBeenCalled();
  showConfirmationDialog({ title: "Leave?", confirmLabel: "Leave", cancelLabel: "Stay", onConfirm, onCancel });
  const [, , nextButtons, nextOptions] = (Alert.alert as jest.Mock).mock.calls[1];
  nextOptions.onDismiss(); nextButtons[0].onPress();
  expect(onCancel).toHaveBeenCalledTimes(1);
});
