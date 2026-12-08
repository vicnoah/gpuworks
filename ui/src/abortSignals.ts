// timeoutSignal aborts when parent does or after milliseconds, whichever comes
// first, with the reason of the one that fired. It stands in for
// AbortSignal.any([parent, AbortSignal.timeout(ms)]): Chrome 109, the last
// release on Windows 7 and 8, has AbortSignal.timeout but not AbortSignal.any.
export function timeoutSignal(parent: AbortSignal, milliseconds: number): AbortSignal {
  const controller = new AbortController();
  const timeout = AbortSignal.timeout(milliseconds);
  const cancel = () => controller.abort(parent.reason);
  if (parent.aborted) cancel();
  else parent.addEventListener("abort", cancel, {once:true, signal:controller.signal});
  timeout.addEventListener("abort", () => controller.abort(timeout.reason), {once:true, signal:controller.signal});
  return controller.signal;
}
