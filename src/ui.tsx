import { HugeiconsIcon as Icon } from "@hugeicons/react";
import {
  AlertCircleIcon,
  Copy01Icon,
  Link01Icon,
  Tick02Icon,
} from "@hugeicons/core-free-icons";
import { useEffect, useRef, useState, type ReactNode } from "react";
import type { Provider } from "./types.ts";
import { PrivateText } from "./privacy.tsx";
import { cn } from "@/lib/utils";
import { Button } from "@/components/ui/button";
import { Alert, AlertDescription } from "@/components/ui/alert";
import {
  Dialog as DialogRoot,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";

export function ProviderIcon({
  provider,
  iconUrl,
  small = false,
  className,
}: {
  provider: Provider;
  iconUrl?: string;
  small?: boolean;
  className?: string;
}) {
  const [failedUrl, setFailedUrl] = useState<string | null>(null);
  return (
    <span
      aria-hidden="true"
      className={cn(
        "inline-flex shrink-0 items-center justify-center overflow-hidden rounded-[8px]",
        small ? "size-5" : "size-7",
        className,
      )}
    >
      {iconUrl && iconUrl !== failedUrl ? (
        <img
          src={iconUrl}
          alt=""
          className="size-full object-contain"
          onError={() => setFailedUrl(iconUrl)}
        />
      ) : provider === "custom" ? (
        <Icon icon={Link01Icon} className="size-full text-muted-foreground" />
      ) : provider === "claude" ? (
        <img
          src="/providers/claude.svg"
          alt=""
          className="size-full object-contain"
        />
      ) : (
        <>
          <img
            src={`/providers/${provider}-light.svg`}
            alt=""
            className="size-full object-contain dark:hidden"
          />
          <img
            src={`/providers/${provider}-dark.svg`}
            alt=""
            className="hidden size-full object-contain dark:block"
          />
        </>
      )}
    </span>
  );
}

export function CopyButton({
  value,
  label = "Copy",
  onError,
}: {
  value: string;
  label?: string;
  onError?: (message: string) => void;
}) {
  const [copied, setCopied] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(timer.current), []);
  return (
    <Button
      variant="outline"
      size="sm"
      type="button"
      aria-label={copied ? "Copied" : label}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          clearTimeout(timer.current);
          timer.current = setTimeout(() => setCopied(false), 1800);
        } catch {
          onError?.(
            "Clipboard access failed. Select and copy the text instead.",
          );
        }
      }}
    >
      <Icon icon={copied ? Tick02Icon : Copy01Icon} data-icon="inline-start" />
      {copied ? "Copied" : label}
    </Button>
  );
}

export function ErrorMessage({ children }: { children: ReactNode }) {
  return (
    <Alert variant="destructive">
      <Icon icon={AlertCircleIcon} />
      <AlertDescription>{children}</AlertDescription>
    </Alert>
  );
}

export function Dialog({
  title,
  description,
  children,
  onClose,
}: {
  title: string;
  description?: string;
  children: ReactNode;
  onClose: () => void;
}) {
  return (
    <DialogRoot
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent className="funnel-scrollbar max-h-[90dvh] overflow-y-auto overscroll-contain sm:max-w-xl">
        <DialogHeader className="pr-8">
          <DialogTitle>
            <PrivateText>{title}</PrivateText>
          </DialogTitle>
          {description && <DialogDescription>{description}</DialogDescription>}
        </DialogHeader>
        {children}
      </DialogContent>
    </DialogRoot>
  );
}
