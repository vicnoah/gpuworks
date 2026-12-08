import { useTranslation } from "react-i18next";
import { InfoItem, InfoItemTitle, InfoItemValue } from "../../components/ui/info-item";

type Props = {
  seriesCount?: number;
  totalVersions?: number;
  distributed?: number;
};

export default function ImageSummaryCards({
  seriesCount,
  totalVersions,
  distributed,
}: Props) {
  const { t } = useTranslation("images");
  const items = [
    { key: "series", value: seriesCount ?? "—" },
    { key: "images", value: totalVersions ?? "—" },
    { key: "distributed", value: distributed ?? "—" },
  ];

  return (
    <div
      className="flex max-w-full flex-wrap items-center gap-x-4 gap-y-1 py-1"
      role="group"
      aria-label={t("page.summary.aria")}
    >
      {items.map(({ key, value }) => (
        <InfoItem
          key={key}
          layout="inline"
          className="gap-1.5 p-0"
          data-testid={`image-summary-${key}`}
        >
          <InfoItemTitle className="text-label font-normal text-fg-muted">{t(`page.summary.${key}`)}</InfoItemTitle>
          <InfoItemValue className="font-normal" data-testid="image-summary-value">{value}</InfoItemValue>
        </InfoItem>
      ))}
    </div>
  );
}
