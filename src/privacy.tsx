import { create } from "zustand";
import { persist } from "zustand/middleware";
import { HugeiconsIcon as Icon } from "@hugeicons/react";
import { ViewIcon, ViewOffIcon } from "@hugeicons/core-free-icons";
import { Button } from "@/components/ui/button";
import { cn } from "@/lib/utils";

export const usePrivacy = create<{
  enabled: boolean;
  toggle: () => void;
}>()(
  persist(
    (set) => ({
      enabled: true,
      toggle: () => set((state) => ({ enabled: !state.enabled })),
    }),
    {
      name: "ai-funnel-privacy",
      partialize: (state) => ({ enabled: state.enabled }),
    },
  ),
);

export function PrivacyButton() {
  const enabled = usePrivacy((state) => state.enabled);
  const toggle = usePrivacy((state) => state.toggle);
  const label = enabled ? "Show private details" : "Hide private details";
  return (
    <Button
      variant={enabled ? "secondary" : "ghost"}
      size="icon-sm"
      aria-label={label}
      title={label}
      aria-pressed={enabled}
      onClick={toggle}
    >
      <Icon icon={enabled ? ViewOffIcon : ViewIcon} />
    </Button>
  );
}

export function PrivateText({
  children,
  whole = false,
}: {
  children: string;
  whole?: boolean;
}) {
  const enabled = usePrivacy((state) => state.enabled);
  const parts = whole ? [children] : children.split(/(\S*@\S*)/g);
  return parts.map((part, index) =>
    whole || part.includes("@") ? (
      <span
        key={index}
        data-slot={whole ? "private-text" : "private-email"}
        aria-hidden={enabled || undefined}
        className={cn(enabled && "blur-sm select-none")}
      >
        {part}
      </span>
    ) : (
      part
    ),
  );
}
