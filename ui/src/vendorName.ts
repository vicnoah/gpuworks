import { useCallback } from "react";
import { useTranslation } from "react-i18next";

import { useVendorDictionary } from "./hooks/useVendorDictionary";
import { vendorFallbackName } from "./vendors";

/** A translate function; any namespace's will do, the key names the vendor one. */
export type VendorTranslate = (key: string, options: { defaultValue: string }) => string;

// Vendor identities come from the API. The vendor namespace
// (i18n/locales/<language>/vendor.json) is the console's only table of their
// display names, one line per vendor id plus "unknown" and
// "unknownFramework"; no other namespace keeps one. A vendor without a line
// there is called what the server calls it, else its id in capitals.
export function vendorName(value: string | undefined, t: VendorTranslate): string {
  const vendor = (value ?? "").trim().toLowerCase();
  if (!vendor) return "—";
  return t(`vendor:${vendor}`, { defaultValue: vendorFallbackName(vendor) });
}

/** vendorName for a component; it renders again when the server's dictionary arrives. */
export function useVendorName(): (vendor?: string) => string {
  const { t } = useTranslation("vendor");
  const vendors = useVendorDictionary();
  return useCallback((vendor?: string) => vendorName(vendor, t), [t, vendors]);
}
