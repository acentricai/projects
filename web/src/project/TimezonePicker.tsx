import { useMemo } from "react";
import { useCurrentMenu } from "./useCurrentMenu.ts";
import * as Popover from "@radix-ui/react-popover";
import { Command } from "cmdk";
import { Check, ChevronDown, Search } from "lucide-react";
import { describeTimezone, listTimezones, matchTimezone } from "./timezones.ts";

export function TimezonePicker({
  value,
  onChange,
}: {
  value: string;
  onChange: (zone: string) => void;
}) {
  const { open, onOpenChange } = useCurrentMenu(value);
  const current = describeTimezone(value);
  const zones = useMemo(
    () => (open ? listTimezones(value) : []),
    [open, value],
  );
  return (
    <Popover.Root open={open} onOpenChange={onOpenChange} modal>
      <Popover.Trigger
        className="ade-input settings-field flex"
        aria-label={`Timezone, ${current.name}`}
      >
        <span>{current.short}</span>
        <span className="zone-name grow">{current.name}</span>
        <ChevronDown />
      </Popover.Trigger>
      <Popover.Portal>
        <Popover.Content
          className="ade-popup zone-menu"
          align="end"
          sideOffset={6}
          collisionPadding={10}
          onOpenAutoFocus={(e) =>
            (e.currentTarget as HTMLElement)
              .querySelector(".zone-check[data-shown]")
              ?.scrollIntoView({ block: "center" })
          }
        >
          <Command
            label="Timezones"
            defaultValue={value}
            filter={matchTimezone}
          >
            <div className="zone-search flex">
              <Search aria-hidden="true" />
              <Command.Input placeholder="Search timezones" />
            </div>
            <div className="zone-scroll">
              <Command.List>
                <Command.Empty className="zone-empty">
                  No timezones found
                </Command.Empty>
                {zones.map(({ id, short, name, offset, keywords }) => (
                  <Command.Item
                    key={id}
                    value={id}
                    keywords={keywords}
                    className="zone-row"
                    onSelect={() => {
                      onChange(id);
                      onOpenChange(false);
                    }}
                  >
                    <span className="zone-short">{short}</span>
                    <span className="zone-name grow">{name}</span>
                    <span className="zone-offset">
                      {short === offset ? "" : offset}
                    </span>
                    <Check
                      className="zone-check"
                      data-shown={id === value || undefined}
                      aria-hidden="true"
                    />
                  </Command.Item>
                ))}
              </Command.List>
            </div>
          </Command>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  );
}
