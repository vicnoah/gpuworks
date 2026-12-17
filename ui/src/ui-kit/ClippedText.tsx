import { useLayoutEffect, useRef, useState } from "react";
import { Tooltip } from "../components/ui/tooltip";

type Props = {
  value?: string;
  fallback?: string;
  axis?: "horizontal" | "vertical";
  className?: string;
};

export default function ClippedText({ value, fallback, axis = "horizontal", className = "block truncate" }: Props) {
  const ref = useRef<HTMLSpanElement>(null);
  const [clipped, setClipped] = useState(false);
  const [open, setOpen] = useState(false);
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const measure = () => {
      const overflow = axis === "vertical"
        ? element.scrollHeight - element.clientHeight
        : element.scrollWidth - element.clientWidth;
      const isClipped = Boolean(value) && overflow > 1;
      setClipped(isClipped);
      if (!isClipped) setOpen(false);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [axis, value]);

  return <Tooltip content={value} forceOpen={clipped && open} onOpenChange={(next) => setOpen(clipped && next)} className="max-w-80 break-all">
    <span ref={ref} className={className} tabIndex={clipped ? 0 : -1}>{value || fallback}</span>
  </Tooltip>;
}
