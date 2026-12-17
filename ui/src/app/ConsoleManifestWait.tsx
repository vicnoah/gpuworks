import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { Spinner } from "../ui-kit/Spinner";
import { consoleExtensions } from "../extensions";
import { useConsolePlatform } from "../extensions/featureAccess";

/**
 * ConsoleManifestWait holds the pages back until the console manifest has
 * answered, when the console has extensions: the manifest says whether the
 * server is limited as a whole, and a limited server's page does not show
 * without its notice. The community console, which nothing limits, never
 * waits. It waits at most MANIFEST_FIRST_READ_DEADLINE_MS (10 s): a first
 * read that has not answered by then is taken as failed, and the pages show
 * without the notice until the late answer brings it. The server refuses
 * every change a limit refuses either way.
 */
export default function ConsoleManifestWait({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  const { settled } = useConsolePlatform();
  if (!settled && consoleExtensions().length > 0) return <Spinner label={t("consoleExtension.loading")} />;
  return <>{children}</>;
}
