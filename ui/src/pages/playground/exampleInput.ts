import { useState } from "react";

interface ExampleInputState {
  key: string;
  auto: string;
  value: string;
}

/**
 * useExampleInput is a primary text input that starts from what the server
 * declares for the model (the operation's example_input, such as
 * Unlimited-SVG's "<image> SVG:"), else from the page's own fallback.
 *
 * When the declared value or the key changes (another model, another
 * conversation), text the user has not touched follows the new value; text
 * the user typed stays.
 */
export function useExampleInput(declared: string | undefined, fallback: string, key = ""): [string, (next: string) => void] {
  const auto = declared ?? fallback;
  const [state, setState] = useState<ExampleInputState>({ key, auto, value: auto });
  let current = state;
  if (state.key !== key || state.auto !== auto) {
    current = { key, auto, value: state.value === state.auto ? auto : state.value };
    setState(current);
  }
  return [current.value, (value: string) => setState({ key, auto, value })];
}
