// The fields of the forms on the pages, from shadcn/ui's Field, Input and
// Select (Base UI) in place of native inputs and <select> (M9-10): a label
// above, the control, a line of help under it.
import { useId, type ComponentProps, type ReactNode } from "react";
import { cn } from "../lib/utils";
import { Field, FieldLabel } from "./ui/field";
import { Input } from "./ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "./ui/select";

export interface Choice {
  value: string;
  label: ReactNode;
  disabled?: boolean;
}

export interface ChooseProps {
  value: string;
  onValueChange: (value: string) => void;
  items: Choice[];
  /** The name of the choice: the combobox's accessible name. */
  label: string;
  id?: string;
  size?: "sm" | "default";
  className?: string;
  disabled?: boolean;
  /** Shown while the value is "" (and no item has that value). */
  placeholder?: ReactNode;
}

export function Choose({ value, onValueChange, items, label, id, size = "sm", className, disabled, placeholder }: ChooseProps) {
  return (
    <Select value={value} onValueChange={(v) => onValueChange(typeof v === "string" ? v : "")} items={items} disabled={disabled}>
      <SelectTrigger id={id} aria-label={label} size={size} className={className}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        {items.map((i) => (
          <SelectItem key={i.value} value={i.value} disabled={i.disabled}>
            {i.label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** A Choose with its label above and help under it. */
export function ChooseField({ hint, className, triggerClassName, ...choose }: Omit<ChooseProps, "id" | "className"> & { hint?: ReactNode; className?: string; triggerClassName?: string }) {
  const id = useId();
  return (
    <Field className={cn("w-auto gap-1.5", className)}>
      <FieldLabel htmlFor={id}>{choose.label}</FieldLabel>
      <Choose id={id} className={cn("min-w-40", triggerClassName)} {...choose} />
      {hint && <Hint>{hint}</Hint>}
    </Field>
  );
}

export interface TextFieldProps extends Omit<ComponentProps<typeof Input>, "onChange" | "value"> {
  label: ReactNode;
  value: string;
  onValueChange: (value: string) => void;
  hint?: ReactNode;
  /** Ids, addresses, checksums: monospace, no spelling. */
  mono?: boolean;
  fieldClassName?: string;
}

/** An Input with its label above and help under it. */
export function TextField({ label, value, onValueChange, hint, mono, fieldClassName, className, ...input }: TextFieldProps) {
  const id = useId();
  return (
    <Field className={cn("gap-1.5", fieldClassName)}>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <Input
        id={id}
        value={value}
        onChange={(e) => onValueChange(e.target.value)}
        autoComplete="off"
        spellCheck={mono ? false : undefined}
        className={cn(mono && "font-mono text-xs", className)}
        {...input}
      />
      {hint && <Hint>{hint}</Hint>}
    </Field>
  );
}

/** Help under a field; a div, as it may hold a list or a paragraph. */
function Hint({ children }: { children: ReactNode }) {
  return (
    <div data-slot="field-description" className="text-xs leading-normal text-muted-foreground">
      {children}
    </div>
  );
}
