import { Alert } from "react-native";

/** Native platform confirmation only; not a general composable modal. */
export interface ConfirmationDialogOptions {
  title: string;
  message?: string;
  confirmLabel: string;
  cancelLabel: string;
  destructive?: boolean;
  onConfirm: () => void;
  onCancel?: () => void;
}

export function showConfirmationDialog(options: ConfirmationDialogOptions): void {
  let resolved = false;
  const finish = (action?: () => void) => {
    if (resolved) return;
    resolved = true;
    action?.();
  };
  Alert.alert(options.title, options.message, [
    { text: options.cancelLabel, style: "cancel", onPress: () => finish(options.onCancel) },
    { text: options.confirmLabel, style: options.destructive ? "destructive" : "default", onPress: () => finish(options.onConfirm) },
  ], { cancelable: true, onDismiss: () => finish(options.onCancel) });
}
