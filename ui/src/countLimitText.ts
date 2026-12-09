// The words for the dimension a count limit counts, as the server names it
// in a LIMIT_EXCEEDED refusal or a count_limit_reached wait (ADR 0102):
// cards of one GPU model name the model; an unknown dimension reads as the
// server wrote it.
export function countLimitDimensionText(
  t: (key: string, options: Record<string, unknown>) => string,
  params: Record<string, unknown> | undefined,
): string {
  const dimension = String(params?.dimension ?? "");
  const model = typeof params?.gpu_model === "string" ? params.gpu_model : "";
  const key = dimension === "cards" && model ? "cards_model" : dimension;
  return t(`countLimitDimension.${key}`, { ns: "deploy", gpu_model: model, defaultValue: dimension });
}
