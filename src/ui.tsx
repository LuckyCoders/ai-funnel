import { HugeiconsIcon as Icon } from "@hugeicons/react";
import {
  AlertCircleIcon,
  Copy01Icon,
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
  small = false,
  className,
}: {
  provider: Provider;
  small?: boolean;
  className?: string;
}) {
  return (
    <span
      aria-hidden="true"
      className={cn(
        "inline-flex shrink-0 items-center justify-center",
        small ? "size-5" : "size-7",
        className,
      )}
    >
      {provider === "claude" ? (
        <img
          src="/providers/claude.svg"
          alt=""
          className="size-full object-contain"
        />
      ) : provider !== "codex" ? (
        <svg
          width="24"
          height="24"
          viewBox="0 0 24 24"
          fill="none"
          xmlns="http://www.w3.org/2000/svg"
          className="size-full text-muted-foreground"
          aria-hidden="true"
        >
          <path
            d="M21 7.35304L21 16.647C21 16.8649 20.8819 17.0656 20.6914 17.1715L12.2914 21.8381C12.1102 21.9388 11.8898 21.9388 11.7086 21.8381L3.30861 17.1715C3.11814 17.0656 3 16.8649 3 16.647L2.99998 7.35304C2.99998 7.13514 3.11812 6.93437 3.3086 6.82855L11.7086 2.16188C11.8898 2.06121 12.1102 2.06121 12.2914 2.16188L20.6914 6.82855C20.8818 6.93437 21 7.13514 21 7.35304Z"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M3.52844 7.29357L11.7086 11.8381C11.8898 11.9388 12.1102 11.9388 12.2914 11.8381L20.5 7.27777"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M12 21L12 12"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinecap="round"
            strokeLinejoin="round"
          />
          <path
            d="M11.6914 11.8285L3.89139 7.49521C3.49147 7.27304 3 7.56222 3 8.01971V16.647C3 16.8649 3.11813 17.0656 3.30861 17.1715L11.1086 21.5048C11.5085 21.727 12 21.4378 12 20.9803V12.353C12 12.1351 11.8819 11.9344 11.6914 11.8285Z"
            fill="currentColor"
            stroke="currentColor"
            strokeWidth="1.5"
            strokeLinejoin="round"
          />
        </svg>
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
  contentClassName,
}: {
  title: string;
  description?: string;
  children: ReactNode;
  onClose: () => void;
  contentClassName?: string;
}) {
  return (
    <DialogRoot
      open
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent
        className={cn(
          "max-h-[90dvh] overflow-y-auto sm:max-w-xl",
          contentClassName,
        )}
      >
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
