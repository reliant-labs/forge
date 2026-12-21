// Scaffolded by forge. Yours to own — forge will not overwrite this file.
//
// The bearer session in the OS keychain / keystore (expo-secure-store), one
// entry per API origin: switching EXPO_PUBLIC_API_URL (a dev machine, a
// staging stack) never presents one server's session to another. The value
// is the opaque `fs_…` credential and when it ends, nothing else — no token
// the identity provider issued ever reaches this device.
import * as SecureStore from "expo-secure-store";

export interface StoredSession {
  session: string;
  expiresAt: string;
}

/** Keychain keys allow letters, digits, '.', '-' and '_'. */
export function sessionKey(apiUrl: string): string {
  return "forge.session." + apiUrl.replace(/\/+$/, "").replace(/[^A-Za-z0-9.-]/g, "_");
}

const OPTIONS: SecureStore.SecureStoreOptions = {
  keychainAccessible: SecureStore.WHEN_UNLOCKED_THIS_DEVICE_ONLY,
};

export async function loadSession(
  apiUrl: string,
  now: Date = new Date(),
): Promise<StoredSession | null> {
  let raw: string | null;
  try {
    raw = await SecureStore.getItemAsync(sessionKey(apiUrl), OPTIONS);
  } catch {
    return null;
  }
  if (!raw) return null;
  try {
    const v = JSON.parse(raw) as Partial<StoredSession>;
    if (typeof v.session !== "string" || !v.session.startsWith("fs_"))
      throw new Error("not a session");
    if (v.expiresAt && new Date(v.expiresAt).getTime() <= now.getTime()) throw new Error("expired");
    return { session: v.session, expiresAt: v.expiresAt ?? "" };
  } catch {
    // Unreadable or past its end: nothing worth keeping.
    await clearSession(apiUrl);
    return null;
  }
}

export async function saveSession(apiUrl: string, value: StoredSession): Promise<void> {
  await SecureStore.setItemAsync(sessionKey(apiUrl), JSON.stringify(value), OPTIONS);
}

export async function clearSession(apiUrl: string): Promise<void> {
  try {
    await SecureStore.deleteItemAsync(sessionKey(apiUrl), OPTIONS);
  } catch {
    // Already gone, or the keychain is locked: the in-memory copy is wiped by the caller.
  }
}
