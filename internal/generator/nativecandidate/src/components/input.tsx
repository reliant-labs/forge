import React from "react";
import { Text, TextInput, View, useColorScheme, type StyleProp, type TextInputProps, type TextStyle, type ViewStyle } from "react-native";
import { colors } from "../tokens";

// Candidate port of pkg/components/native/components/input.tsx; not registered.
export type InputSize = "sm" | "md" | "lg";
export interface InputProps extends Omit<TextInputProps, "style"> {
  inputSize?: InputSize;
  invalid?: boolean;
  label?: string;
  errorText?: string;
  required?: boolean;
  containerStyle?: StyleProp<ViewStyle>;
  inputStyle?: StyleProp<TextStyle>;
}
export type InputRef = React.ComponentRef<typeof TextInput>;
const sizes = { sm: "min-h-9 text-xs", md: "min-h-11 text-sm", lg: "min-h-13 text-base" } as const;
const Input: React.ForwardRefExoticComponent<InputProps & React.RefAttributes<InputRef>> = React.forwardRef<InputRef, InputProps>(function Input({ inputSize = "md", invalid, label, errorText, required, containerStyle, inputStyle, editable, accessibilityLabel, accessibilityState, placeholderTextColor, ...rest }, ref) {
  const palette = colors[useColorScheme() ?? "light"];
  const isInvalid = invalid || !!errorText;
  return <View className="w-full" style={containerStyle}>
    {label ? <Text className="mb-1 text-sm font-medium text-foreground">{label}{required ? <Text className="text-destructive"> *</Text> : null}</Text> : null}
    <TextInput {...rest} ref={ref} editable={editable} accessibilityLabel={accessibilityLabel ?? label} accessibilityState={{ ...accessibilityState, disabled: editable === false }}
      placeholderTextColor={placeholderTextColor ?? palette.mutedForeground}
      className={`rounded-md border px-3 py-2 text-foreground ${sizes[inputSize]} ${isInvalid ? "border-destructive" : "border-border"} ${editable === false ? "bg-muted text-muted-foreground" : "bg-background"}`}
      style={inputStyle} />
    {errorText ? <Text className="mt-1 text-xs text-destructive">{errorText}</Text> : null}
  </View>;
});
export default Input;
