import { message } from "../ui-kit/feedback";
import { useTranslation } from "react-i18next";
import { api, type Deployment } from "../api";
import { Button } from "../components/ui/button";
import DeploymentDetailNotice from "./DeploymentDetailNotice";
import { useOrder } from "./useOrder";

// ImageSourcesOutdatedAlert says that the deployment still pulls its image
// from the sources its template listed when it was created, and offers the
// refresh that takes the template's current ones. Whether they are out of
// date is the server's (image_sources_outdated); the console compares none.
export function ImageSourcesOutdatedAlert({ dep, onChanged }: { dep: Deployment; onChanged: () => void }) {
  const { t } = useTranslation("deployments");
  const { busy, run } = useOrder();
  if (!dep.image_sources_outdated) return null;
  const refresh = async () => {
    const refused = await run(() => api.refreshDeploymentImageSources(dep.id));
    if (refused !== null) {
      message.error(t("detail.imageSources.refreshFailed", { detail: refused }));
      return;
    }
    message.success(t("detail.imageSources.refreshed"));
    onChanged();
  };
  return (
    <DeploymentDetailNotice
      type="warning"
      message={t("detail.imageSources.outdated")}
      description={t("detail.imageSources.outdatedFix")}
      action={<Button variant="tertiary" size="sm" loading={busy} onClick={() => void refresh()}>{t("detail.imageSources.refresh")}</Button>}
    />
  );
}
