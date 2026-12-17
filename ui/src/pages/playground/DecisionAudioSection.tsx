import { useTranslation } from "react-i18next";
import { Badge } from "../../components/ui/badge";
import { Button } from "../../components/ui/button";
import { formatBytes } from "../../format";
import type { InputField, MediaFormat } from "../../inferenceApi";
import { ConsoleIcon } from "../../ui-kit/consoleIcons";
import { FileUpload } from "../../ui-kit/FileUpload";
import { HelpTip } from "../../ui-kit/HelpTip";
import { OptionSelect } from "../../ui-kit/OptionSelect";

export interface DecisionAudioClip {
  key: string;
  name: string;
  sizeBytes: number;
  dataURL: string;
  objectURL: string;
  role?: string;
  roleCustomized: boolean;
}

export function revokeAudioClipURL(clip: DecisionAudioClip) {
  if (clip.objectURL.startsWith("blob:") && typeof URL.revokeObjectURL === "function") {
    URL.revokeObjectURL(clip.objectURL);
  }
}

export function formatDeclaredMediaLabels(formats?: MediaFormat[]): string {
  if (!formats?.length) return "";
  const seen = new Set<string>();
  const labels: string[] = [];
  for (const format of formats) {
    const ext = format.extensions?.[0]?.replace(/^\./, "").toUpperCase();
    const subtype = format.mime.split("/")[1]?.toUpperCase();
    const label = ext || subtype || format.mime;
    if (label && !seen.has(label)) {
      seen.add(label);
      labels.push(label);
    }
  }
  return labels.join(" / ");
}

export function acceptAttributeFromFormats(formats?: MediaFormat[]): string {
  if (!formats?.length) return "audio/*";
  return formats.flatMap((format) => [format.mime, ...(format.extensions ?? [])]).join(",");
}

export default function DecisionAudioSection({
  clips,
  pendingCount = 0,
  audioField,
  rolesField,
  onAddFile,
  onRoleChange,
  onMoveUp,
  onRemove,
}: {
  clips: DecisionAudioClip[];
  pendingCount?: number;
  audioField?: InputField;
  rolesField?: InputField;
  onAddFile: (file: File | null) => void;
  onRoleChange: (key: string, role: string) => void;
  onMoveUp: (index: number) => void;
  onRemove: (key: string) => void;
}) {
  const { t } = useTranslation("playground");
  const roleValues = rolesField?.options ?? [];
  const hasRoles = roleValues.length > 0;
  const roleLabel = (option: string) => t(`decision.audioRoleOption.${option}`, { defaultValue: option });
  const roleOptions = roleValues.map((option) => ({ value: option, label: roleLabel(option) }));
  // The help lists the model's declared defaults per clip count, so it says
  // what the role selects will do and changes with the catalog.
  const roleDefaults = (rolesField?.defaults_by_count ?? [])
    .map((roles, index) => (roles.length
      ? t("decision.audioRoleDefaultsEntry", { count: index + 1, roles: roles.map(roleLabel).join(" / ") })
      : ""))
    .filter(Boolean);
  const roleHelp = roleDefaults.length
    ? t("decision.audioRoleHelp", { defaults: roleDefaults.join(t("decision.audioRoleDefaultsSeparator")) })
    : "";
  const maxItems = audioField?.max_items && audioField.max_items > 0 ? audioField.max_items : undefined;
  const atLimit = maxItems !== undefined && clips.length + pendingCount >= maxItems;
  const formatLabels = formatDeclaredMediaLabels(audioField?.formats);
  const accept = acceptAttributeFromFormats(audioField?.formats);

  let emptyHint = t("decision.audioEmptyHint");
  if (maxItems !== undefined && formatLabels) {
    emptyHint = t("decision.audioEmptyHintTyped", { max: maxItems, formats: formatLabels });
  } else if (maxItems !== undefined) {
    emptyHint = t("decision.audioEmptyHintMax", { max: maxItems });
  } else if (formatLabels) {
    emptyHint = t("decision.audioEmptyHintFormats", { formats: formatLabels });
  }

  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5">
          <h5 className="text-fg-default font-medium">
            {t("decision.audios")}
            {audioField?.required && <span className="ml-0.5 text-danger" aria-hidden="true">*</span>}
          </h5>
          {hasRoles && roleHelp && <HelpTip content={roleHelp} label={t("decision.audioRoleHelpLabel")} />}
        </div>
        {clips.length > 0 && (
          <span className="text-label text-fg-muted">{t("decision.audioCount", { count: clips.length })}</span>
        )}
      </div>
      <FileUpload
        aria-label={t("decision.addAudios")}
        accept={accept}
        disabled={atLimit}
        value={null}
        onChange={onAddFile}
      />
      {clips.length === 0 ? (
        <div className="flex flex-col gap-0.5">
          <p className="text-label text-fg-muted">{emptyHint}</p>
          {audioField?.required && (
            <p className="text-label text-fg-muted">{t("decision.audioRequiredNote")}</p>
          )}
        </div>
      ) : (
        <ol className="flex flex-col gap-2" aria-label={t("decision.audios")}>
          {clips.map((clip, index) => (
            <li key={clip.key} className="flex flex-col gap-1.5 rounded-lg border border-border p-2.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex min-w-[140px] flex-1 items-center gap-2">
                  <Badge color="blue" size="sm" className="shrink-0 font-mono">
                    {`audio_${index}`}
                  </Badge>
                  <span className="min-w-0 flex-1 truncate text-fg-default" title={clip.name}>
                    {clip.name}
                  </span>
                  <span className="shrink-0 text-label text-fg-muted">{formatBytes(clip.sizeBytes)}</span>
                </div>
                <div className="ml-auto flex shrink-0 items-center gap-1">
                  {hasRoles && (
                    <div className="w-32 shrink-0">
                      <OptionSelect
                        aria-label={t("decision.audioRole", { index })}
                        value={clip.role ?? roleValues[0]}
                        options={roleOptions}
                        onChange={(role) => onRoleChange(clip.key, role)}
                      />
                    </div>
                  )}
                  <Button
                    variant="ghost"
                    size="xs"
                    iconOnly
                    disabled={index === 0}
                    aria-label={t("decision.moveAudioUp", { name: clip.name })}
                    onClick={() => onMoveUp(index)}
                  >
                    <ConsoleIcon.chevronDown className="rotate-180" />
                  </Button>
                  <Button
                    variant="ghost"
                    size="xs"
                    iconOnly
                    aria-label={t("decision.removeAudio", { name: clip.name })}
                    onClick={() => onRemove(clip.key)}
                  >
                    <ConsoleIcon.close />
                  </Button>
                </div>
              </div>
              <audio
                controls
                preload="metadata"
                src={clip.objectURL}
                aria-label={t("decision.previewAudio", { name: clip.name })}
                className="h-7 w-full"
              />
            </li>
          ))}
        </ol>
      )}
    </div>
  );
}
