// Form fields on shadcn/ui's Field and Input, as in the web admin.
import { useId, type ComponentProps, type ReactNode } from "react";
import { cn } from "../lib/utils";
import { Checkbox } from "./ui/checkbox";
import { Field, FieldLabel } from "./ui/field";
import { Input } from "./ui/input";

export interface TextFieldProps extends Omit<ComponentProps<typeof Input>, "onChange" | "value"> {
  label: ReactNode;
  value: string;
  onValueChange: (value: string) => void;
  hint?: ReactNode;
  error?: ReactNode;
  mono?: boolean;
}

export function TextField({ label, value, onValueChange, hint, error, mono, className, ...input }: TextFieldProps) {
  const id = useId();
  const help = error ?? hint;
  return (
    <Field className="gap-1.5">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Input
        id={id}
        value={value}
        onChange={(e) => onValueChange(e.target.value)}
        spellCheck={mono ? false : undefined}
        aria-invalid={error ? true : undefined}
        aria-describedby={help ? `${id}-help` : undefined}
        className={cn(mono && "font-mono", className)}
        {...input}
      />
      {help && (
        <div id={`${id}-help`} className={cn("text-xs leading-normal", error ? "text-danger-text" : "text-muted-foreground")}>
          {help}
        </div>
      )}
    </Field>
  );
}

export function CheckField({ checked, onCheckedChange, label, hint, disabled }: { checked: boolean; onCheckedChange: (on: boolean) => void; label: ReactNode; hint?: ReactNode; disabled?: boolean }) {
  return (
    <label className={cn("flex items-start gap-2.5 text-sm", disabled && "opacity-50")}>
      <Checkbox className="mt-0.5" checked={checked} onCheckedChange={onCheckedChange} disabled={disabled} />
      <span className="min-w-0 space-y-0.5">
        <span className="block">{label}</span>
        {hint && <span className="block text-xs text-muted-foreground">{hint}</span>}
      </span>
    </label>
  );
}

export function SoftwareChecks({ items, chosen, onChange }: { items: { name: string; description: string }[]; chosen: string[]; onChange: (names: string[]) => void }) {
  return (
    <div className="divide-y rounded-lg border">
      {items.map((s) => (
        <div key={s.name} className="px-3 py-2.5">
          <CheckField
            checked={chosen.includes(s.name)}
            onCheckedChange={(on) => onChange(on ? [...chosen, s.name] : chosen.filter((n) => n !== s.name))}
            label={<span className="font-medium">{s.name}</span>}
            hint={s.description}
          />
        </div>
      ))}
    </div>
  );
}
