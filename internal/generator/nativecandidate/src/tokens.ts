// Non-style props (placeholder, ActivityIndicator) need actual native colors.
// Keep these values in sync with styles/global.css until a shared token source exists.
export const colors = {
  light: { mutedForeground: "#6b7280", foreground: "#111827", primaryForeground: "#ffffff", destructiveForeground: "#ffffff" },
  dark: { mutedForeground: "#9ca3af", foreground: "#f9fafb", primaryForeground: "#ffffff", destructiveForeground: "#ffffff" },
} as const;
