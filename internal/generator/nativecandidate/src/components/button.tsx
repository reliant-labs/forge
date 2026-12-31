import React from "react";
import { ActivityIndicator, Pressable, Text, View, useColorScheme, type PressableProps, type StyleProp, type TextStyle, type ViewStyle } from "react-native";
import { colors } from "../tokens";

// Candidate port of pkg/components/native/components/button.tsx; not registered.
export type ButtonVariant = "primary" | "secondary" | "outline" | "ghost" | "danger";
export type ButtonSize = "sm" | "md" | "lg";
export interface ButtonProps extends Omit<PressableProps, "children" | "style"> {
  children?: React.ReactNode;
  variant?: ButtonVariant;
  size?: ButtonSize;
  fullWidth?: boolean;
  isLoading?: boolean;
  style?: StyleProp<ViewStyle>;
  textStyle?: StyleProp<TextStyle>;
}
const sizes = {
  sm: { container: "px-3 py-1", label: "text-xs" },
  md: { container: "px-4 py-2", label: "text-sm" },
  lg: { container: "px-5 py-3", label: "text-base" },
} as const;
const variants = {
  primary: "border-primary bg-primary",
  secondary: "border-muted bg-muted",
  outline: "border-border bg-transparent",
  ghost: "border-transparent bg-transparent",
  danger: "border-destructive bg-destructive",
} as const;
const labels = {
  primary: "text-primary-foreground",
  secondary: "text-muted-foreground",
  outline: "text-foreground",
  ghost: "text-foreground",
  danger: "text-destructive-foreground",
} as const;
export default function Button({ children, variant = "primary", size = "md", fullWidth, isLoading, disabled, style, textStyle, accessibilityState, ...rest }: ButtonProps) {
  const palette = colors[useColorScheme() ?? "light"];
  const isDisabled = !!(disabled || isLoading);
  const indicator = variant === "primary" ? palette.primaryForeground : variant === "danger" ? palette.destructiveForeground : variant === "secondary" ? palette.mutedForeground : palette.foreground;
  // Fade neither the primary label nor its fill when pressed: group opacity can
  // reduce their contrast even if the resting palette meets 4.5:1.
  const pressFeedback = variant === "primary"
    ? { backgroundColor: palette.primaryPressed, borderColor: palette.primaryPressed }
    : { opacity: 0.7 };
  return <Pressable {...rest} accessibilityRole={rest.accessibilityRole ?? "button"} accessibilityState={{ ...accessibilityState, disabled: isDisabled, busy: !!isLoading }} disabled={isDisabled}
    className={`flex-row items-center justify-center rounded-md border ${variants[variant]} ${sizes[size].container} ${fullWidth ? "self-stretch" : ""}`}
    style={({ pressed }) => [pressed && !isDisabled && pressFeedback, isDisabled && { opacity: 0.5 }, style]}>
    {isLoading ? <ActivityIndicator size="small" color={indicator} style={{ marginRight: 8 }} /> : null}
    {typeof children === "string" ? <Text className={`font-semibold ${sizes[size].label} ${labels[variant]}`} style={textStyle}>{children}</Text> : <View className="flex-row items-center">{children}</View>}
  </Pressable>;
}
