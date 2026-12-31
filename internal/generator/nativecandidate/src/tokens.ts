// Native color props and the Pressable style callback take literal colors.
// Shared colors must match styles/global.css until a shared token source exists.
export const colors = {
  light: { mutedForeground: "#6b7280", foreground: "#111827", primaryForeground: "#ffffff", primaryPressed: "#1e40af", destructiveForeground: "#ffffff" },
  dark: { mutedForeground: "#9ca3af", foreground: "#f9fafb", primaryForeground: "#ffffff", primaryPressed: "#2c6ae7", destructiveForeground: "#ffffff" },
} as const;
