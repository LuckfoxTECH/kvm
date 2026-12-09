import { useCallback, useEffect, useState } from "react";
import { useReactAt } from "i18n-auto-extractor/react";

import api from "@/api";
import enJSON from "@/locales/en.json";
import zhJSON from "@/locales/zh.json";
import { DEVICE_API } from "@/ui.config";

// Language packs are JSON files the user drops on the device. They carry the
// same keys as en.json (md5 of the English source text, first ten hex chars),
// and only the entries they translate: everything else keeps falling back to
// the bundled English dictionary.

export interface LanguagePackInfo {
  code: string;
  name: string;
  entries: number;
}

export interface LanguagePack {
  code: string;
  name: string;
  messages: Record<string, string>;
}

// A dictionary fetched once is kept in localStorage, because the login page
// renders before the device is unlocked and the pack endpoint rejects it then.
const DICTIONARY_CACHE_PREFIX = "language-pack-dictionary:";

function readCachedDictionary(code: string): Record<string, string> | null {
  try {
    const raw = window.localStorage.getItem(DICTIONARY_CACHE_PREFIX + code);
    if (!raw) return null;
    const parsed = JSON.parse(raw) as unknown;
    if (!parsed || typeof parsed !== "object") return null;
    return parsed as Record<string, string>;
  } catch {
    return null;
  }
}

function writeCachedDictionary(code: string, dictionary: Record<string, string>) {
  try {
    window.localStorage.setItem(DICTIONARY_CACHE_PREFIX + code, JSON.stringify(dictionary));
  } catch {
    // Quota or private mode: the cache is an optimisation, never a requirement.
  }
}

/** Built-in languages ship inside the bundle and cannot be replaced. */
export function isBuiltInLanguage(code: string): boolean {
  return code === "en" || code === "zh";
}

function languagePackURL(code?: string): string {
  if (!code) return `${DEVICE_API}/language-packs`;
  return `${DEVICE_API}/language-packs/${encodeURIComponent(code)}`;
}

async function errorMessage(res: Response): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    return body.error || `HTTP ${res.status}`;
  } catch {
    return `HTTP ${res.status}`;
  }
}

export async function fetchLanguagePacks(): Promise<LanguagePackInfo[]> {
  const res = await api.GET(languagePackURL());
  if (!res.ok) throw new Error(await errorMessage(res));
  const body = (await res.json()) as { packs?: LanguagePackInfo[] };
  return body.packs ?? [];
}

export async function fetchLanguagePack(code: string): Promise<LanguagePack> {
  const res = await api.GET(languagePackURL(code));
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json()) as LanguagePack;
}

export async function uploadLanguagePack(pack: LanguagePack): Promise<LanguagePackInfo> {
  const res = await api.POST(languagePackURL(), pack);
  if (!res.ok) throw new Error(await errorMessage(res));
  return (await res.json()) as LanguagePackInfo;
}

export async function deleteLanguagePack(code: string): Promise<void> {
  const res = await api.DELETE(languagePackURL(code));
  if (!res.ok) throw new Error(await errorMessage(res));
}

/**
 * Dictionary for one uploaded pack: English first, pack entries on top. That
 * spread is the fallback rule -- a pack that only translates a handful of
 * strings still produces a complete dictionary.
 */
export async function languagePackDictionary(
  code: string,
  english: Record<string, string>,
): Promise<Record<string, string>> {
  const pack = await fetchLanguagePack(code);
  return { ...english, ...pack.messages };
}

/**
 * Dictionary for any language code -- built-in languages straight from the
 * bundle, uploaded packs merged over English. Never throws: an unreadable pack
 * falls back to its cached copy, then to English, instead of leaving the UI
 * keyless.
 */
export async function resolveLanguageDictionary(
  code: string,
): Promise<Record<string, string>> {
  if (code === "zh") return zhJSON;
  if (!code || code === "en") return enJSON;
  try {
    const dictionary = await languagePackDictionary(code, enJSON);
    writeCachedDictionary(code, dictionary);
    return dictionary;
  } catch {
    return readCachedDictionary(code) ?? enJSON;
  }
}

/**
 * Points the i18n runtime at one language code.
 *
 * Every surface that renders text -- boot, login page, header -- goes through
 * here, so an uploaded pack cannot be silently replaced by a bundled
 * dictionary on the next mount.
 */
export function useApplyLanguage(): (code: string) => Promise<void> {
  const { setCurrentLang } = useReactAt();

  return useCallback(
    async (code: string) => {
      setCurrentLang(code, await resolveLanguageDictionary(code));
    },
    [setCurrentLang],
  );
}

export function useLanguagePacks() {
  const [packs, setPacks] = useState<LanguagePackInfo[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const refresh = useCallback(async () => {
    setLoading(true);
    try {
      const next = await fetchLanguagePacks();
      setPacks(next);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  return { packs, loading, error, refresh };
}
