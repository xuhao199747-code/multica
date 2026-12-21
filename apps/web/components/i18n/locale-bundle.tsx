"use client";

import type { ComponentType, ReactNode } from "react";
import dynamic from "next/dynamic";
import type { LocaleResources, SupportedLocale } from "@multica/core/i18n";
import { reportBootEvent } from "@multica/core/platform/boot-beacon";
import { AppReadyGate } from "@/components/boot-loading";

export interface LocaleBundleProps {
  children: (resources: Record<string, LocaleResources>) => ReactNode;
}

// Keep SSR enabled: the same bundle must be ready for server rendering and
// hydration. The resource callback stays within the client component tree.
function trackedLoader(
  locale: SupportedLocale,
  load: () => Promise<{ default: ComponentType<LocaleBundleProps> }>,
) {
  return () => {
    reportBootEvent("locale_chunk_start", { locale });
    return load().then(
      (module) => {
        reportBootEvent("locale_chunk_loaded", { locale });
        return module;
      },
      (error: unknown) => {
        reportBootEvent("locale_chunk_error", {
          locale,
          message: error instanceof Error ? error.message : String(error),
        });
        throw error;
      },
    );
  };
}

const BUNDLES: Record<SupportedLocale, ComponentType<LocaleBundleProps>> = {
  en: dynamic<LocaleBundleProps>(trackedLoader("en", () => import("./bundles/en"))),
  "zh-Hans": dynamic<LocaleBundleProps>(trackedLoader("zh-Hans", () => import("./bundles/zh-Hans"))),
  "zh-Hant": dynamic<LocaleBundleProps>(trackedLoader("zh-Hant", () => import("./bundles/zh-Hant"))),
  ko: dynamic<LocaleBundleProps>(trackedLoader("ko", () => import("./bundles/ko"))),
  ja: dynamic<LocaleBundleProps>(trackedLoader("ja", () => import("./bundles/ja"))),
  fr: dynamic<LocaleBundleProps>(trackedLoader("fr", () => import("./bundles/fr"))),
  es: dynamic<LocaleBundleProps>(trackedLoader("es", () => import("./bundles/es"))),
  ru: dynamic<LocaleBundleProps>(trackedLoader("ru", () => import("./bundles/ru"))),
  "pt-BR": dynamic<LocaleBundleProps>(trackedLoader("pt-BR", () => import("./bundles/pt-BR"))),
};

export function LocaleBundle({
  locale,
  children,
}: { locale: SupportedLocale } & LocaleBundleProps) {
  const Bundle = BUNDLES[locale];
  return (
    <Bundle>
      {(resources) => (
        <AppReadyGate locale={locale}>{children(resources)}</AppReadyGate>
      )}
    </Bundle>
  );
}
