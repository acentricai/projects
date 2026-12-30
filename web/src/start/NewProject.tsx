import { useEffect, useEffectEvent, useState } from "react";
import { personalMachines } from "../account/machines.ts";
import { CallError, explain } from "../api/client.ts";
import { useLive, useLiveStore } from "../api/useLive.ts";
import { leaveNewProject } from "../app/route.ts";
import { ModelRow } from "../project/ModelRow.tsx";
import {
  Avatar,
  AvatarPicker,
  Button,
  Input,
  ProviderMark,
  useToast,
  Welcome,
  WelcomeForm,
  type AvatarLook,
} from "../ui/index.ts";
import { accountLabel } from "../ui/providers.ts";
import { AccountChoices } from "./AccountChoices.tsx";
import { ManagerChoices, type Place } from "./ManagerChoices.tsx";
import { useCreation } from "./useCreation.ts";
import { useModelAccess } from "./useModelAccess.ts";
import "./new-project.css";

const png = "data:image/png;base64,";

/** The screen at /new: a name, the accounts and models, and the Manager. The draft lives only here. */
export function NewProject() {
  const notify = useToast();
  const live = useLiveStore();
  const { create, busy: creating, ready } = useCreation();
  const access = useModelAccess();
  const [step, setStep] = useState<1 | 2 | 3>(1);
  const [name, setName] = useState("");
  const [avatar, setAvatar] = useState<AvatarLook>(() => ({ gradient: Math.floor(Math.random() * 6) }));
  const [drawing, setDrawing] = useState(false);
  /** The account and the model whose settings are open. */
  const [editing, setEditing] = useState("");
  const [controls, setControls] = useState("");
  const [place, setPlace] = useState<Place>({ machine: "", size: "small" });
  const [problem, setProblem] = useState("");

  const machines = useLive(personalMachines);
  const chosen = machines.value?.find(({ id }) => id === place.machine);
  const unavailable = !!place.machine && (!!machines.error || !chosen?.available);
  const busy = creating || drawing;
  const title = name.trim();
  const account = access.accounts.find(({ id }) => id === editing);
  const { manager } = access;
  const canContinue = !!manager.model && !access.failed && !access.loading;

  function back() {
    if (busy) return;
    setProblem("");
    if (controls) setControls("");
    else if (editing) setEditing("");
    else if (step === 1) leaveNewProject();
    else setStep(step === 3 ? 2 : 1);
  }
  const escape = useEffectEvent(back);
  useEffect(() => {
    function onKey(event: KeyboardEvent) {
      if (event.key === "Escape" && !event.defaultPrevented) escape();
    }
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);
  useEffect(() => {
    scrollTo(0, 0);
  }, [step, editing, controls]);

  function submit() {
    if (busy) return;
    setProblem("");
    if (step === 1) {
      if (!title) return;
      if (new TextEncoder().encode(title).length > 256)
        return setProblem("That project name is too long. Try a shorter one.");
      setStep(2);
    } else if (account) back();
    else if (!canContinue) return;
    else if (step === 2) setStep(3);
    else if (!unavailable && ready) void save();
  }

  async function save() {
    const { enabled, account, model } = manager;
    if (!account || !model) return;
    try {
      await create({
        name: title,
        avatar: avatar.picture ? { picture: avatar.picture.slice(png.length) } : avatar,
        grants: Object.fromEntries(enabled.map((a) => [a.id, a.grants])),
        manager: { account: account.id, model: model.id },
        ...(place.machine ? { machine: place.machine } : { size: place.size }),
      });
    } catch (error) {
      const code = error instanceof CallError && error.code;
      if (code === "busy") live.refresh(personalMachines);
      if (code === "denied") {
        setStep(2);
        access.refresh();
      }
      setProblem(
        explain(error, {
          busy: "This machine is in use. Choose another one.",
          denied: "The available models changed. Check them and try again.",
          conflict: "An earlier try already created this project. You find it in the project menu.",
        }),
      );
    }
  }

  const heading =
    step === 1
      ? "Name your project"
      : step === 3
        ? `Set up ${title}’s manager`
        : controls
          ? `Model settings for ${title}`
          : account
            ? `${accountLabel(account)} models for ${title}`
            : `Accounts & models for ${title}`;
  const mark = <Avatar {...avatar} />;
  return (
    <div className="new-project" data-step={step}>
      <Welcome key={editing || step} title={heading} logo={mark}>
        <WelcomeForm
          onSubmit={(e) => {
            e.preventDefault();
            submit();
          }}
        >
          {step === 1 && (
            <>
              <Input
                autoFocus
                aria-label="Project name"
                placeholder="Project name"
                autoComplete="off"
                spellCheck={false}
                maxLength={256}
                value={name}
                onChange={(e) => {
                  setName(e.target.value);
                  setProblem("");
                }}
              />
              <AvatarPicker
                label="Project"
                avatar={avatar}
                update={async ({ gradient, picture }) => (picture ? { picture: png + picture } : { gradient })}
                save={(_, change) => {
                  setDrawing(true);
                  change()
                    .then(setAvatar)
                    .catch((error: unknown) => notify(explain(error), true))
                    .finally(() => setDrawing(false));
                }}
              >
                {mark}
              </AvatarPicker>
            </>
          )}
          {step === 2 && !account && <AccountChoices access={access} edit={setEditing} />}
          {step === 2 && account && (
            <div className="setup-fields">
              <div className="settings-card setup-models" data-controls={!!controls || undefined}>
                <div className="flex setup-identity">
                  <ProviderMark provider={account.provider} />
                  {account.email || account.id}
                </div>
                {account.models
                  ?.filter(({ id }) => !controls || controls === id)
                  .map((model) => (
                    <ModelRow
                      key={model.id}
                      model={model}
                      account={account.id}
                      grants={account.grants}
                      earlier={account.earlier}
                      controlsPage={{ id: controls, open: setControls }}
                      save={(change) => access.edit(account.id, change)}
                    />
                  ))}
              </div>
            </div>
          )}
          {step === 3 && (
            <ManagerChoices
              access={access}
              busy={busy}
              place={place}
              setPlace={(next) => {
                setPlace(next);
                setProblem("");
              }}
              machines={{ ...machines, failed: !!machines.error, refresh: () => live.refresh(personalMachines) }}
              unavailable={unavailable}
            />
          )}
          {problem && (
            <div role="alert" className="red">
              {problem}
            </div>
          )}
          <Button
            kind="primary"
            type="submit"
            busy={creating}
            disabled={busy || (step === 3 && (unavailable || !ready)) || (step === 1 ? !title : !account && !canContinue)}
          >
            {creating ? "Creating project…" : step === 3 ? "Create project" : account ? "Done" : "Continue"}
          </Button>
          {!account && (
            <Button kind="ghost" disabled={busy} onClick={back}>
              {step === 1 ? "Cancel" : "Back"}
            </Button>
          )}
        </WelcomeForm>
        <div
          className="setup-progress flex"
          role="progressbar"
          aria-label="New project"
          aria-valuemin={1}
          aria-valuemax={3}
          aria-valuenow={step}
        >
          {[1, 2, 3].map((n) => (
            <span key={n} data-active={n <= step || undefined} />
          ))}
        </div>
      </Welcome>
    </div>
  );
}
