"use client";

import type { ComponentType, ReactNode } from "react";
import dynamic from "next/dynamic";
import type { LocaleResources, SupportedLocale } from "@multica/core/i18n";
import { BootLoadingScreen } from "@/components/boot-loading";

export interface LocaleBundleProps {
  children: (resources: Record<string, LocaleResources>) => ReactNode;
}

// Keep SSR enabled: the same bundle must be ready for server rendering and
// hydration. The resource callback stays within the client component tree.
const loading = () => <BootLoadingScreen />;
const BUNDLES: Record<SupportedLocale, ComponentType<LocaleBundleProps>> = {
  en: dynamic<LocaleBundleProps>(() => import("./bundles/en"), { loading }),
  "zh-Hans": dynamic<LocaleBundleProps>(() => import("./bundles/zh-Hans"), { loading }),
  "zh-Hant": dynamic<LocaleBundleProps>(() => import("./bundles/zh-Hant"), { loading }),
  ko: dynamic<LocaleBundleProps>(() => import("./bundles/ko"), { loading }),
  ja: dynamic<LocaleBundleProps>(() => import("./bundles/ja"), { loading }),
  fr: dynamic<LocaleBundleProps>(() => import("./bundles/fr"), { loading }),
  es: dynamic<LocaleBundleProps>(() => import("./bundles/es"), { loading }),
  ru: dynamic<LocaleBundleProps>(() => import("./bundles/ru"), { loading }),
  "pt-BR": dynamic<LocaleBundleProps>(() => import("./bundles/pt-BR"), { loading }),
};

export function LocaleBundle({
  locale,
  children,
}: { locale: SupportedLocale } & LocaleBundleProps) {
  const Bundle = BUNDLES[locale];
  return <Bundle>{children}</Bundle>;
}
