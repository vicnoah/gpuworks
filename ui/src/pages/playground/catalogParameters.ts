import { initialParameterState } from "./ParametersPanel";
import type { ParameterDefinition, ParameterState, PlaygroundModel, StreamOptionDefinition } from "./types";

/** chatRequestDefaults is what the model's chat operation declares its requests start from (request_defaults). */
export function chatRequestDefaults(model: PlaygroundModel | undefined): Record<string, unknown> | undefined {
  const defaults = model?.operations.find((operation) => operation.type === "openai.chat")?.request_defaults;
  return defaults && Object.keys(defaults).length ? defaults : undefined;
}

function fitsPanel(definition: ParameterDefinition, value: unknown): boolean {
  if (definition.kind === "string") return typeof value === "string";
  if (typeof value !== "number" || !Number.isFinite(value)) return false;
  if (definition.kind === "integer" && !Number.isInteger(value)) return false;
  return (definition.minimum === undefined || value >= definition.minimum)
    && (definition.maximum === undefined || value <= definition.maximum);
}

/**
 * catalogParameters is the parameter state a chat with the model starts
 * from: the dictionary defaults, with each of the model's request_defaults
 * switched on. A default the panel has a field for (and can hold) goes there;
 * any other goes into the extra parameters. Either way the user sees it and
 * can change or remove it before sending.
 */
export function catalogParameters(definitions: ParameterDefinition[], streamOptions: StreamOptionDefinition[], defaults?: Record<string, unknown>): ParameterState {
  const state = initialParameterState(definitions, streamOptions);
  const extra: Record<string, unknown> = {};
  for (const [name, value] of Object.entries(defaults || {})) {
    const definition = definitions.find((item) => item.name === name);
    if (definition && fitsPanel(definition, value)) {
      state.enabled[name] = true;
      state.values[name] = value;
    } else {
      extra[name] = value;
    }
  }
  if (Object.keys(extra).length) state.extraJSON = JSON.stringify(extra, null, 2);
  return state;
}

/**
 * parametersForModelSwitch is a column's parameters after it switches from
 * one model to another. When neither model declares request defaults the
 * user's parameters stay as they are; otherwise the request parameters start
 * over from the new model's (so one model's sampling does not leak into
 * another's), keeping the system prompt, stream options and priority class.
 */
export function parametersForModelSwitch(
  current: ParameterState,
  from: Record<string, unknown> | undefined,
  to: Record<string, unknown> | undefined,
  definitions: ParameterDefinition[],
  streamOptions: StreamOptionDefinition[],
): ParameterState {
  if (!from && !to) return current;
  const next = catalogParameters(definitions, streamOptions, to);
  return { ...next, systemPrompt: current.systemPrompt, streamOptions: current.streamOptions ?? next.streamOptions, priorityClass: current.priorityClass };
}

/** modelSwitchParameters is the store's ParametersForModel for the playground's chat models. */
export function modelSwitchParameters(models: PlaygroundModel[], definitions: ParameterDefinition[], streamOptions: StreamOptionDefinition[]) {
  const defaultsOf = (id: string) => chatRequestDefaults(models.find((model) => model.id === id));
  return (current: ParameterState, from: string, to: string) =>
    parametersForModelSwitch(current, defaultsOf(from), defaultsOf(to), definitions, streamOptions);
}
