import { Input } from "./components/ui/input";

const units = [
  [1e9, "B"],
  [1e6, "M"],
  [1e3, "K"],
] as const;

export function parseLimit(raw: string, name: string) {
  const text = raw.trim().toUpperCase();
  if (!text) return null;
  const match = /^(\d+)(?:\.(\d+))?\s*([KMB]?)$/.exec(text);
  if (!match) return undefined;
  const decimals = name.endsWith("USD") ? 6 : 0;
  const scale =
    decimals +
    (match[3] === "B" ? 9 : match[3] === "M" ? 6 : match[3] === "K" ? 3 : 0);
  const fraction = (match[2] ?? "").replace(/0+$/, "");
  if (fraction.length > scale) return undefined;
  const amount = Number(match[1] + fraction.padEnd(scale, "0"));
  if (!Number.isSafeInteger(amount) || (name === "dailyLimit" && amount === 0))
    return undefined;
  return amount / 10 ** decimals;
}

export function limitValue(data: FormData, name: string) {
  const amount = parseLimit(String(data.get(name) ?? ""), name);
  if (amount === undefined)
    throw new Error("Check the highlighted limits. Use numbers or K, M, B.");
  return amount;
}

export function LimitInput({
  id,
  name,
  value,
  onChange,
  disabled,
}: {
  id: string;
  name: string;
  value: string;
  onChange: (value: string) => void;
  disabled: boolean;
}) {
  const amount = parseLimit(value, name);
  const unit = units.find(([size]) => amount != null && amount >= size);
  const invalid = amount === undefined;
  const hint = invalid
    ? name === "dailyLimit"
      ? "Enter a positive whole number"
      : name.endsWith("USD")
        ? "Use up to 6 decimal places"
        : "Enter a nonnegative whole number"
    : amount === null
      ? ""
      : /[kmb]$/i.test(value.trim())
        ? amount.toLocaleString("en-US", { maximumFractionDigits: 6 })
        : unit
          ? `${amount / unit[0]}${unit[1]}`
          : "";
  return (
    <div className="min-w-0">
      <Input
        id={id}
        name={name}
        placeholder="No limit"
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value)}
        aria-invalid={invalid}
        aria-describedby={hint ? `${id}-hint` : undefined}
        autoComplete="off"
      />
      {hint && (
        <div
          id={`${id}-hint`}
          aria-live="polite"
          className={
            invalid
              ? "mt-1 text-xs text-destructive"
              : "mt-1 text-right text-xs tabular-nums text-muted-foreground"
          }
        >
          {hint}
        </div>
      )}
    </div>
  );
}
