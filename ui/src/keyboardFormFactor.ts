import type { KeyCombo } from "./keyboardLayouts";

// The on-screen keyboard has two independent dimensions:
//
//   - KeyboardLayout   (keyboardLayouts.ts) which character sits on each key
//   - KeyboardFormFactor (this file)        which keys physically exist
//
// Every language layout embeds the extra keys of the keyboard it was authored
// on, so switching the form factor has to add or remove those keys instead of
// assuming one fixed row shape. Transforming the layout keeps the language
// layouts untouched.
//
// The two dimensions are chosen independently and are meant to describe the same
// physical board: a Brazilian ABNT2 keyboard is ABNT2 + pt-BR, an Apple Japanese
// keyboard is JIS_MAC + ja-JP. Mismatched pairs are allowed (an ANSI board typing
// the pt-BR character set is a real setup); they just render the keys the chosen
// structure has.

export type KeyboardFormFactor = "ANSI" | "ISO" | "JIS" | "JIS_MAC" | "ABNT2";

export const keyboardFormFactorOptions: { value: KeyboardFormFactor; label: string }[] = [
  { value: "ANSI", label: "ANSI (US)" },
  { value: "ISO", label: "ISO (Europe)" },
  { value: "JIS", label: "JIS (Japan)" },
  { value: "JIS_MAC", label: "JIS (Mac)" },
  { value: "ABNT2", label: "ABNT2 (Brazil)" },
];

export function isKeyboardFormFactor(value: unknown): value is KeyboardFormFactor {
  return (
    value === "ANSI" ||
    value === "ISO" ||
    value === "JIS" ||
    value === "JIS_MAC" ||
    value === "ABNT2"
  );
}

// ABNT2 (Brazil) is the ISO base plus the "/ ?" key (ABNT_C1, HID usage 0x87)
// right of Right Shift. It is a structure of its own so a Brazilian board keeps
// that key no matter which character set the user types with.
export function isAbnt2FormFactor(formFactor: KeyboardFormFactor): boolean {
  return formFactor === "ABNT2";
}

// Structure families, i.e. which group of extra keys a board carries: ABNT2 is an
// ISO board with one more key, and Apple's Japanese board is a JIS board that
// spells the yen and IME keys differently.
export function isIsoFormFactor(formFactor: KeyboardFormFactor): boolean {
  return formFactor === "ISO" || formFactor === "ABNT2";
}

export function isJisFormFactor(formFactor: KeyboardFormFactor): boolean {
  return formFactor === "JIS" || formFactor === "JIS_MAC";
}

// Character overrides that belong to the structure rather than to a language.
// Only JIS_MAC needs them: the physical yen key of an Apple JIS board reports
// International3 (0x89), and the Japanese (Windows) layout sends Yen (0x88) for
// "\", "¥" and "|". Pasting text on a Mac JIS board has to follow the board, so
// the three characters are re-pointed at the button the structure inserted.
export function formFactorCharOverrides(
  formFactor: KeyboardFormFactor,
): Record<string, KeyCombo> {
  if (formFactor !== "JIS_MAC") return {};
  return {
    "\\": { key: "YenMac" },
    "¥": { key: "YenMac" },
    "|": { key: "YenMac", shift: true },
  };
}

// Legends for the keys a structure owns. A layout may label them itself (pt-BR does
// for its "/ ?" key), so these only have to cover the pairs that do not match:
// an ABNT2 board typing English still prints "/" and "?", not the Japanese "ろ".
export function formFactorKeyDisplayOverrides(
  formFactor: KeyboardFormFactor,
): Record<string, string> {
  if (formFactor === "ABNT2") return { KeyRO: "/", "(KeyRO)": "?" };
  return {};
}

// Left of the Z row on ISO keyboards, absent on ANSI and JIS.
const ISO_ONLY = ["IntlBackslash"];

// Keys only a JIS keyboard has, grouped by what inserts them. YenMac/Lang1/Lang2
// are the Apple spellings, and an existing one counts as "already present"
// instead of being replaced.
const JIS_YEN_KEYS = ["Yen", "YenMac"];
const JIS_RO_KEYS = ["KeyRO"];

// ABNT2 (Brazil) carries exactly one key the default arrangements lack: "/ ?"
// right of Right Shift. It is listed separately from JIS_RO_KEYS even though the
// names coincide today, so a change to the Japanese set cannot move the Brazilian
// one. The name is a HID coincidence: both keys sit on usage 0x87
// (International1) without the two arrangements sharing any ancestry.
const ABNT2_RO_KEYS = ["KeyRO"];
const JIS_IME_KEYS = [
  "Henkan",
  "Muhenkan",
  "KatakanaHiragana",
  "Lang1",
  "Lang2",
];

// What a Windows JIS layout gets when it carries none of the keys above: the
// 106/109 set. The Apple spellings belong to the Mac structure alone, and
// inserting them everywhere would put them on an English layout.
const JIS_IME_INSERT = ["Henkan", "Muhenkan", "KatakanaHiragana"];

const JIS_ONLY = [...JIS_YEN_KEYS, ...JIS_RO_KEYS, ...JIS_IME_KEYS];

// An Apple JIS board has none of the Windows IME keys: 英数 (LANG2) sits left of
// the space bar and かな (LANG1) right of it. The row is written out whole
// instead of patched per key because every IME key of the Windows row is
// replaced, not moved, and the remaining modifiers keep their positions.
const MAC_MODIFIER_ROW =
  "ControlLeft MetaLeft AltLeft Lang2 Space Lang1 AltRight MetaRight ContextMenu ControlRight";

const tokens = (row: string) => row.split(" ").filter(Boolean);

// Shift rows wrap a key in parentheses ("(Digit1)"), so every comparison and
// removal has to look at the bare key name.
const bare = (token: string) => token.replace(/[()]/g, "");

const has = (row: string, key: string) => tokens(row).some(t => bare(t) === key);

const hasAny = (row: string, keys: string[]) =>
  tokens(row).some(t => keys.includes(bare(t)));

// Presence has to be judged across the whole layout, not per row: ja_JP keeps its
// yen key on the digit row while the key name it occupies elsewhere is Backslash,
// so a per-row check inserts a second yen.
const rowsHave = (rows: string[], keys: string[]) =>
  rows.some(row => hasAny(row, keys));

function removeKeys(row: string, keys: string[]) {
  return tokens(row)
    .filter(t => !keys.includes(bare(t)))
    .join(" ");
}

function insertAfter(row: string, anchor: string, keys: string[]) {
  const list = tokens(row);
  const at = list.findIndex(t => bare(t) === anchor);
  if (at === -1) return row;
  list.splice(at + 1, 0, ...keys);
  return list.join(" ");
}

function insertBefore(row: string, anchor: string, keys: string[]) {
  const list = tokens(row);
  const at = list.findIndex(t => bare(t) === anchor);
  if (at === -1) return row;
  list.splice(at, 0, ...keys);
  return list.join(" ");
}

// The Apple yen key is the same physical key with its own usage, so a layout
// authored on a Windows JIS board has to be renamed rather than re-inserted.
const renameToMacYen = (row: string) => row.replace(/\bYen\b/g, "YenMac");

function applyToRow(row: string, formFactor: KeyboardFormFactor) {
  // A JIS board has no key left of Z, so IntlBackslash always goes. The JIS-only
  // keys are left in place: a layout authored on such a board placed them where
  // the board has them, and stripping them here only to re-insert them elsewhere
  // moved the yen key off the digit row.
  if (isJisFormFactor(formFactor)) return removeKeys(row, ISO_ONLY);
  // ABNT2 keeps ISO_ONLY: the ABNT2 "\ |" key sits exactly where ISO puts
  // IntlBackslash. Nothing Japanese is on an ABNT2 board either, so the JIS-only
  // keys are dropped as usual.
  if (formFactor === "ABNT2") return removeKeys(row, JIS_ONLY);

  // Dropping a JIS key never needs a stand-in: ANSI keeps its own backslash key
  // wherever the language layout put it, and ISO gains IntlBackslash below.
  return removeKeys(row, [...ISO_ONLY, ...JIS_ONLY]);
}

// Shift rows carry parenthesised key names so each row can have its own label
// (see "(Backslash)": "|"). Keys added to a shift row have to follow that
// convention or they render the unshifted character.
export type LayoutVariant = "default" | "shift";

export function applyFormFactor(
  rows: string[],
  formFactor: KeyboardFormFactor,
  variant: LayoutVariant = "default",
): string[] {
  const wrap = (names: string[]) =>
    variant === "shift" ? names.map(name => `(${name})`) : names;

  const out = rows.map(row =>
    // A layout authored on a Windows JIS board spells the yen key "Yen", and the
    // Apple structure has no such key. Renaming before anything else keeps the key
    // on the row the layout put it on instead of re-inserting it next to Backslash.
    applyToRow(formFactor === "JIS_MAC" ? renameToMacYen(row) : row, formFactor),
  );

  // ISO is ANSI plus the extra key left of Z; the right shift shrinks to make
  // room for it, which a uniform-width virtual keyboard cannot express, so the
  // key count is the only thing that changes here.
  if (isIsoFormFactor(formFactor)) {
    const zRow = out.findIndex(row => has(row, "KeyZ"));
    if (zRow !== -1 && !has(out[zRow], "IntlBackslash")) {
      out[zRow] = insertAfter(out[zRow], "ShiftLeft", wrap(ISO_ONLY));
    }
    // The ABNT2 "/ ?" key (SC 73, IntlRo) is the key immediately left of the
    // right shift: KBDBR runs `... OEM_2 (; :) ABNT_C1 (/ ?) RSHIFT`. It is added
    // only when the layout has none, so an authored row keeps its own placement.
    if (formFactor === "ABNT2" && !rowsHave(out, ABNT2_RO_KEYS)) {
      const shiftRow = out.findIndex(row => has(row, "ShiftRight"));
      if (shiftRow !== -1) {
        out[shiftRow] = insertBefore(out[shiftRow], "ShiftRight", wrap(ABNT2_RO_KEYS));
      }
    }
    return out;
  }

  if (isJisFormFactor(formFactor)) {
    // A layout authored on a JIS keyboard (ja_JP) already carries the extra keys,
    // and re-adding them would duplicate a key the author placed deliberately, so
    // each group is only added when the layout has none.

    // Yen takes the position where ANSI has its rightmost backslash. The Apple
    // board has the same key with its own usage, so only its spelling is added:
    // inserting both would print two yen keys on a Mac structure.
    const yenInsert = formFactor === "JIS_MAC" ? ["YenMac"] : JIS_YEN_KEYS;
    if (!rowsHave(out, JIS_YEN_KEYS)) {
      const backslashRow = out.findIndex(row => has(row, "Backslash"));
      if (backslashRow !== -1) {
        out[backslashRow] = insertAfter(out[backslashRow], "Backslash", wrap(yenInsert));
      }
    }

    // "ro" is the key left of the right shift (SC 73 on both JIS and ABNT2:
    // `... Slash KeyRO ShiftRight`), matching what ja_JP authors by hand.
    if (!rowsHave(out, JIS_RO_KEYS)) {
      const shiftRow = out.findIndex(row => has(row, "ShiftRight"));
      if (shiftRow !== -1) {
        out[shiftRow] = insertBefore(out[shiftRow], "ShiftRight", wrap(JIS_RO_KEYS));
      }
    }

    if (formFactor === "JIS_MAC") {
      // The IME keys are plain keys, so the shifted row gets the same names
      // instead of the parenthesised spelling the Windows layout needs.
      return out.map(row =>
        tokens(row).includes("Space") ? MAC_MODIFIER_ROW : row,
      );
    }

    // The IME keys sit left of the space bar on a 106/109 keyboard. They are not
    // shifted characters, so they keep their plain names in both rows.
    if (!rowsHave(out, JIS_IME_KEYS)) {
      const spaceRow = out.findIndex(row => has(row, "Space"));
      if (spaceRow !== -1) {
        out[spaceRow] = insertBefore(out[spaceRow], "Space", JIS_IME_INSERT);
      }
    }
  }

  return out;
}
