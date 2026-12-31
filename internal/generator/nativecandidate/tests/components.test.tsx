import { readFileSync } from "node:fs";
import { join } from "node:path";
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
  expect(button.props.style({ pressed: true }).filter(Boolean)).toEqual([{ opacity: 0.5 }]);
  const secondary = render(<Button variant="secondary">Save</Button>).root.findByType("Pressable" as any);
  expect(secondary.props.style({ pressed: true })).toContainEqual({ opacity: 0.7 });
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

function themeColor(scheme: "light" | "dark", token: string): string {
  const css = readFileSync(join(__dirname, "../styles/global.css"), "utf8");
  const theme = css.match(new RegExp(`@variant ${scheme}\\s*\\{([^}]+)\\}`))?.[1];
  const hex = theme?.match(new RegExp(`--color-${token}:\\s*(#[\\da-f]{6});`, "i"))?.[1];
  if (!hex) throw new Error(`Missing CSS color token ${scheme}/${token}`);
  return hex;
}

function rgb(hex: string): number[] {
  if (!/^#[\da-f]{6}$/i.test(hex)) throw new Error(`Expected opaque sRGB hex, got ${hex}`);
  return [1, 3, 5].map(start => parseInt(hex.slice(start, start + 2), 16) / 255);
}

function over(front: number[], back: number[], opacity: number): number[] {
  return front.map((channel, index) => channel * opacity + back[index] * (1 - opacity));
}

function luminance(rgb: number[]): number {
  const weights = [0.2126, 0.7152, 0.0722];
  return weights.reduce((sum, weight, index) => {
    const srgb = rgb[index];
    const linear = srgb <= 0.04045 ? srgb / 12.92 : ((srgb + 0.055) / 1.055) ** 2.4;
    return sum + weight * linear;
  }, 0);
}

function contrast(a: number[], b: number[]): number {
  const x = luminance(a);
  const y = luminance(b);
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

function primaryAppearance(scheme: "light" | "dark", pressed: boolean) {
  (globalThis as any).__scheme = scheme;
  const tree = render(<Button>Continue</Button>);
  const button = tree.root.findByType("Pressable" as any);
  const label = tree.root.findByType("Text" as any);
  const fillToken = button.props.className.match(/(?:^|\s)bg-([\w-]+)(?:\s|$)/)?.[1];
  const labelToken = label.props.className.match(/(?:^|\s)text-([\w-]+-foreground)(?:\s|$)/)?.[1];
  if (!fillToken || !labelToken) throw new Error("Missing primary button fill or label utility");
  const { opacity = 1, backgroundColor } = Object.assign({}, ...button.props.style({ pressed }).filter(Boolean));
  const surface = rgb(themeColor(scheme, "background"));
  // Model translucent group compositing over the theme surface, not a native screenshot.
  return {
    fill: over(rgb(backgroundColor ?? themeColor(scheme, fillToken)), surface, opacity),
    label: over(rgb(themeColor(scheme, labelToken)), surface, opacity),
  };
}

test.each([
  ["light", false], ["light", true], ["dark", false], ["dark", true],
] as const)("primary button label meets 4.5:1 in %s appearance (pressed = %s)", (scheme, pressed) => {
  const { label, fill } = primaryAppearance(scheme, pressed);
  expect(contrast(label, fill)).toBeGreaterThanOrEqual(4.5);
});

test.each(["light", "dark"] as const)("primary button has a distinct pressed fill in %s appearance", scheme => {
  const resting = primaryAppearance(scheme, false);
  const pressed = primaryAppearance(scheme, true);
  // Guard the intended palette change; this is not an accessibility standard for state differences.
  expect(contrast(resting.fill, pressed.fill)).toBeGreaterThanOrEqual(1.25);
});

test.each([
  ["light", true], ["light", false], ["dark", true], ["dark", false],
] as const)("input placeholder uses %s theme tokens (editable = %s)", (scheme, editable) => {
  (globalThis as any).__scheme = scheme;
  const input = render(<Input label="Name" placeholder="Enter a name" editable={editable} />).root.findByType("TextInput" as any);
  const placeholder = themeColor(scheme, "muted-foreground");
  const surface = editable ? "background" : "muted";
  expect(input.props).toMatchObject({ placeholder: "Enter a name", placeholderTextColor: placeholder, accessibilityLabel: "Name", accessibilityState: { disabled: !editable } });
  expect(input.props.className.split(/\s+/)).toContain(`bg-${surface}`);
  // Source token contrast for editable placeholder text, not a native render claim.
  if (editable) {
    expect(contrast(rgb(placeholder), rgb(themeColor(scheme, surface)))).toBeGreaterThanOrEqual(4.5);
  }
  const overridden = render(<Input label="Name" placeholder="Enter a name" editable={editable} placeholderTextColor="#00ff00" />).root.findByType("TextInput" as any);
  expect(overridden.props).toMatchObject({ placeholderTextColor: "#00ff00", accessibilityLabel: "Name" });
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
