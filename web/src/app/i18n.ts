import * as i18n from "@solid-primitives/i18n"
import { createResource, createSignal } from "solid-js"
export { i18n }

// Use ?raw so index.json metadata stays inlined in the entry chunk instead of
// sharing module IDs with dynamic lang/*/entry.ts imports (which emitted 21
// modulepreload chunks in index.html).
const rawLangs = import.meta.glob<string>("~/lang/*/index.json", {
  eager: true,
  query: "?raw",
  import: "default",
})
const langs: Record<string, string> = Object.fromEntries(
  Object.entries(rawLangs).map(([path, raw]) => [
    path,
    (JSON.parse(raw) as { lang: string }).lang,
  ]),
)

// Keep appearance translations independent of generated language entry files.
const appearanceModules = import.meta.glob<Record<string, string>>(
  "~/lang/*/appearance.json",
  { import: "default" },
)
const appearanceDictCache = new Map<string, Record<string, string>>()
const fetchAppearanceDictionary = async (
  locale: string,
): Promise<Record<string, string>> => {
  const cached = appearanceDictCache.get(locale)
  if (cached) return cached

  const loadLocale = async (code: string) => {
    const loader = appearanceModules[`/src/lang/${code}/appearance.json`]
    return loader ? await loader() : {}
  }

  const [english, translated] =
    locale === "en"
      ? [await loadLocale("en"), {}]
      : await Promise.all([loadLocale("en"), loadLocale(locale)])

  const merged = Object.fromEntries(
    Object.entries({ ...english, ...translated }).map(([key, value]) => [
      `appearance.${key}`,
      value,
    ]),
  )
  appearanceDictCache.set(locale, merged)
  return merged
}

// all available languages
export const languages = Object.keys(langs).map((langPath) => {
  const langCode = langPath.split("/")[3]
  const langName = langs[langPath] as string
  return { code: langCode, lang: langName }
})

// determine browser's default language
const userLang = navigator.language.toLowerCase()
const defaultLang =
  languages.find((lang) => lang.code.toLowerCase() === userLang)?.code ||
  languages.find(
    (lang) => lang.code.toLowerCase().split("-")[0] === userLang.split("-")[0],
  )?.code ||
  "en"

// Get initial language from localStorage or fallback to defaultLang
export let initialLang = localStorage.getItem("lang") ?? defaultLang

if (!languages.some((lang) => lang.code === initialLang)) {
  initialLang = defaultLang
}

// Type imports
// use `type` to not include the actual dictionary in the bundle
import type * as en from "~/lang/en/entry"

export type Lang = keyof typeof langs
export type RawDictionary = typeof en.dict
export type Dictionary = i18n.Flatten<RawDictionary>

// English dictionary cache for fallback
let enDictCache: Dictionary | null = null

const fetchEnDict = async (): Promise<Dictionary> => {
  if (!enDictCache) {
    const [mod, appearance] = await Promise.all([
      import("~/lang/en/entry"),
      fetchAppearanceDictionary("en"),
    ])
    enDictCache = {
      ...i18n.flatten(mod.dict),
      ...appearance,
    } as Dictionary
  }
  return enDictCache
}

// Fetch and flatten the dictionary, with English fallback
const fetchDictionary = async (locale: Lang): Promise<Dictionary> => {
  try {
    if (locale === "en") {
      return await fetchEnDict()
    }
    // Fetch locale dictionary, English fallback, and appearance strings in parallel
    const [mod, enDict, appearance] = await Promise.all([
      import(`~/lang/${locale}/entry.ts`),
      fetchEnDict(),
      fetchAppearanceDictionary(locale),
    ])
    const flatDict = i18n.flatten(mod.dict as RawDictionary)
    return {
      ...enDict,
      ...flatDict,
      ...appearance,
    } as Dictionary
  } catch (err) {
    console.error(`Error loading dictionary for locale: ${locale}`, err)
    // Fallback to English if the requested locale fails to load
    if (locale !== "en") {
      return await fetchEnDict()
    }
    throw new Error(`Failed to load dictionary for ${locale}`)
  }
}

// Signals to track current language and dictionary state
export const [currentLang, setCurrentLang] = createSignal<Lang>(initialLang)

export const [dict] = createResource(currentLang, fetchDictionary)
