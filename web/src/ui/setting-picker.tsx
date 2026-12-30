import * as Menu from "@radix-ui/react-dropdown-menu";
import { Check, ChevronDown } from "lucide-react";
import { SettingRow } from "./setting-row.tsx";

type Option = {
  id: string;
  label: string;
  detail?: string;
  disabled?: boolean;
};

export function SettingPicker({
  name,
  description,
  value,
  options,
  placeholder,
  onChange,
}: {
  name: string;
  description?: string;
  value: string;
  options: Option[];
  placeholder?: string;
  onChange: (id: string) => void;
}) {
  const label =
    options.find((o) => o.id === value)?.label ?? placeholder ?? value;
  return (
    <SettingRow name={name} description={description}>
      <Menu.Root>
        <Menu.Trigger
          className="ade-input settings-field flex"
          aria-label={name + ", " + label}
          disabled={!options.some((o) => !o.disabled)}
        >
          <span className="sidebar-name grow">{label}</span>
          <ChevronDown aria-hidden="true" />
        </Menu.Trigger>
        <Menu.Portal>
          <Menu.Content
            className="ade-popup sidebar-menu setting-menu"
            align="end"
            sideOffset={5}
            collisionPadding={10}
          >
            <Menu.RadioGroup
              aria-label={name}
              value={value}
              onValueChange={(id) => {
                if (id !== value) onChange(id);
              }}
            >
              {options.map((o) => (
                <Menu.RadioItem
                  key={o.id}
                  className="sidebar-item"
                  value={o.id}
                  disabled={o.disabled}
                >
                  <span className="sidebar-name grow">
                    {o.label}
                    {o.detail && <small>{o.detail}</small>}
                  </span>
                  {o.id === value && <Check aria-hidden="true" />}
                </Menu.RadioItem>
              ))}
            </Menu.RadioGroup>
          </Menu.Content>
        </Menu.Portal>
      </Menu.Root>
    </SettingRow>
  );
}
