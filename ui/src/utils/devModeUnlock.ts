// Developer mode unlock ticket.
//
// The device only accepts the setDevModeState RPC with a ticket that was issued
// after it checked the password and, when enrolled, the authenticator code. The
// ticket lives in memory: a page reload asks again rather than leaving an unlock
// lying around in session storage.
let ticket: string | null = null;
let expiresAt = 0;

export const DEV_MODE_UNLOCK_REQUIRED = -32003;

export function storeDevUnlockTicket(value: string, expiresAtISO?: string) {
  ticket = value;
  const parsed = expiresAtISO ? Date.parse(expiresAtISO) : NaN;
  // Fall back to the shorter of the two server promises, so a missing timestamp
  // never turns into a ticket that outlives the device side window.
  expiresAt = Number.isNaN(parsed) ? Date.now() + 14 * 60 * 1000 : parsed;
}

export function currentDevUnlockTicket(): string {
  if (!ticket) return "";
  if (Date.now() >= expiresAt) {
    ticket = null;
    expiresAt = 0;
    return "";
  }
  return ticket;
}

export function clearDevUnlockTicket() {
  ticket = null;
  expiresAt = 0;
}
