import { useRef, useState } from "react";
import { useReactAt } from "i18n-auto-extractor/react";

import { Button } from "@components/Button";
import Card from "@components/Card";
import { ConfirmDialog } from "@components/ConfirmDialog";
import LoadingSpinner from "@components/LoadingSpinner";
import { SettingsPageHeader } from "@components/Settings/SettingsPageheader";
import UploadSvg from "@/assets/second/upload.svg?react";
import { cx } from "@/cva.config";
import { text_primary_color } from "@/layout/theme_color";
import enJSON from "@/locales/en.json";
import notifications from "@/notifications";
import {
  isBuiltInLanguage,
  uploadLanguagePack,
  deleteLanguagePack,
  fetchLanguagePacks,
  type LanguagePack,
  type LanguagePackInfo,
} from "@/hooks/useLanguagePacks";

interface LanguagePackManageProps {
  /** Uploaded packs, built-in languages come from the bundle. */
  packs: LanguagePackInfo[];
  loading: boolean;
  /** Language currently selected in the UI. */
  language: string;
  onBack: () => void;
  onRefresh: () => Promise<void>;
  onUse: (code: string) => void;
}

const builtInLanguages: Array<{ code: string; name: string }> = [
  { code: "en", name: "English" },
  { code: "zh", name: "中文" },
];

// The list keeps showing five rows before it starts scrolling, so a handful of
// packs stay visible without pushing the upload zone off the page.
const visibleRows = 5;

export default function LanguagePackManage(props: LanguagePackManageProps) {
  const { packs, loading, language, onBack, onRefresh, onUse } = props;
  const { $at } = useReactAt();
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(false);
  // A pack whose code is already installed. It is written only after the user
  // confirms that the messages on the device may be thrown away.
  const [pending, setPending] = useState<{ pack: LanguagePack; existing: LanguagePackInfo } | null>(
    null,
  );

  const store = async (pack: LanguagePack) => {
    setUploading(true);
    try {
      await uploadLanguagePack(pack);
      // No switch here: the new pack only shows up in the list, the user picks
      // it from the language selector when they actually want it.
      await onRefresh();
      notifications.success($at("Language pack uploaded"));
    } catch (err) {
      notifications.error(
        `${$at("Failed to upload language pack")}: ${err instanceof Error ? err.message : String(err)}`,
      );
    } finally {
      setUploading(false);
      setPending(null);
    }
  };

  const upload = async (file: File) => {
    if (!file.name.toLowerCase().endsWith(".json")) {
      notifications.error($at("Only .json files are supported"));
      return;
    }
    let pack: LanguagePack;
    try {
      const parsed = JSON.parse(await file.text()) as {
        code?: unknown;
        name?: unknown;
        messages?: unknown;
      };
      // The device validates the whole pack again and answers with a message
      // naming the offending field, so only the shape is checked here.
      if (
        typeof parsed.code !== "string" ||
        typeof parsed.name !== "string" ||
        !parsed.messages ||
        typeof parsed.messages !== "object"
      ) {
        throw new Error($at("Expected { code, name, messages }"));
      }
      pack = {
        code: parsed.code,
        name: parsed.name,
        messages: parsed.messages as Record<string, string>,
      };
    } catch (err) {
      notifications.error(
        `${$at("Failed to upload language pack")}: ${err instanceof Error ? err.message : String(err)}`,
      );
      return;
    }

    // The pack is stored as <code>.json, so a different file with the same code
    // replaces the installed one wholesale. Ask the device for the current list
    // instead of trusting the one captured when this page mounted.
    try {
      const installed = await fetchLanguagePacks();
      const existing = installed.find(item => item.code === pack.code);
      if (existing) {
        setPending({ pack, existing });
        return;
      }
    } catch (err) {
      notifications.error(
        `${$at("Failed to load language pack")}: ${err instanceof Error ? err.message : String(err)}`,
      );
      return;
    }
    await store(pack);
  };

  const downloadTemplate = () => {
    const template = {
      code: "xx",
      name: "Your Language",
      messages: enJSON,
    };
    const blob = new Blob([JSON.stringify(template, null, 2)], {
      type: "application/json",
    });
    const url = URL.createObjectURL(blob);
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = "language-pack-template.json";
    anchor.click();
    URL.revokeObjectURL(url);
  };

  const remove = async (code: string) => {
    try {
      await deleteLanguagePack(code);
      await onRefresh();
      notifications.success($at("Language pack deleted"));
      if (language === code) onUse("en");
    } catch (err) {
      notifications.error(
        `${$at("Failed to delete language pack")}: ${err instanceof Error ? err.message : String(err)}`,
      );
    }
  };

  return (
    <div className="space-y-4 pb-[50px]">
      <SettingsPageHeader
        title={$at("Language Packs")}
        description={$at("Manage the interface language packs installed on the device")}
      />

      <div className="space-y-2">
        <h3 className="text-sm font-semibold text-black dark:text-white">
          {$at("Installed language packs")}
        </h3>
        <div
          className="space-y-2 overflow-y-auto pr-1"
          style={{ maxHeight: `calc(${visibleRows} * 64px)` }}
        >
          {builtInLanguages.map(item => (
            <PackRow
              key={item.code}
              code={item.code}
              name={item.name}
              subtitle={$at("Built-in, cannot be deleted")}
              active={language === item.code}
              onUse={onUse}
            />
          ))}
          {packs.map(pack => (
            <PackRow
              key={pack.code}
              code={pack.code}
              name={pack.name}
              subtitle={`${pack.entries} ${$at("entries")}`}
              active={language === pack.code}
              onUse={onUse}
              onDelete={remove}
            />
          ))}
          {loading && packs.length === 0 ? (
            <div className="flex items-center justify-center py-6">
              <LoadingSpinner className="h-5 w-5" />
            </div>
          ) : null}
          {!loading && packs.length === 0 ? (
            <p className="py-2 text-sm text-slate-500 dark:text-slate-400">
              {$at("No language packs uploaded yet")}
            </p>
          ) : null}
        </div>
        <p className="text-xs text-slate-500 dark:text-slate-400">
          {$at("User packs are stored on the device in")}{" "}
          <code className="rounded bg-slate-100 px-1 py-0.5 dark:bg-slate-800">
            /userdata/picokvm/language-packs/&lt;code&gt;.json
          </code>
        </p>
      </div>

      <div onClick={() => !uploading && fileInputRef.current?.click()} className="block select-none">
        <Card
          className={cx("transition-all duration-300", {
            "cursor-pointer hover:bg-blue-50/50 dark:hover:bg-blue-900/50": !uploading,
          })}
        >
          <div className="w-full px-4 py-6">
            <div className="flex flex-col items-center justify-center gap-1 text-center">
              {uploading ? (
                <LoadingSpinner className="h-6 w-6" />
              ) : (
                <UploadSvg className={`h-[24px] w-[24px] shrink-0 ${text_primary_color}`} />
              )}
              <div
                style={{ fontSize: "14px", fontWeight: "400" }}
                className="text-[rgba(22,152,217,1)] dark:text-white"
              >
                {uploading
                  ? $at("Uploading")
                  : $at("Click here to upload a .json language file")}
              </div>
            </div>
          </div>
        </Card>
      </div>
      <input
        ref={fileInputRef}
        type="file"
        accept=".json,application/json"
        className="hidden"
        onChange={event => {
          const file = event.target.files?.[0];
          // Reset first: picking the same file twice must fire onChange again.
          event.target.value = "";
          if (file) void upload(file);
        }}
      />

      <div className="flex justify-end gap-x-2">
        <Button
          size="SM"
          theme="primary"
          text={$at("Download en template")}
          onClick={downloadTemplate}
        />
        <Button size="SM" theme="light" text={$at("Back")} onClick={onBack} />
      </div>

      <ConfirmDialog
        open={pending !== null}
        onClose={() => {
          if (!uploading) setPending(null);
        }}
        variant="warning"
        title={$at("Replace existing language pack?")}
        confirmText={$at("Overwrite")}
        cancelText={$at("Cancel")}
        isConfirming={uploading}
        onConfirm={() => {
          if (pending) void store(pending.pack);
        }}
        description={
          <>
            <p>
              {$at(
                "A pack with code {{code}} already exists. Uploading replaces all of its messages.",
              ).replace("{{code}}", pending?.existing.code ?? "")}
            </p>
            {pending ? (
              <ul className="mt-2 space-y-1">
                <li>
                  {$at("Currently installed")}: {pending.existing.name} ·{" "}
                  {pending.existing.entries} {$at("entries")}
                </li>
                {pending.existing.name !== pending.pack.name ? (
                  <li>
                    {$at("New name")}: {pending.pack.name}
                  </li>
                ) : null}
              </ul>
            ) : null}
          </>
        }
      />
    </div>
  );
}

function PackRow(props: {
  code: string;
  name: string;
  subtitle: string;
  active: boolean;
  onUse: (code: string) => void;
  onDelete?: (code: string) => void;
}) {
  const { code, name, subtitle, active, onUse, onDelete } = props;
  const { $at } = useReactAt();
  const builtIn = isBuiltInLanguage(code);

  return (
    <div
      className={`flex items-center gap-x-3 rounded border px-3 py-2 ${
        active
          ? "border-blue-500 dark:border-blue-500"
          : "border-slate-200 dark:border-slate-700"
      }`}
    >
      <div className="min-w-0">
        <div className="flex items-center gap-x-2">
          <span className="truncate text-sm font-medium text-black dark:text-white">
            {name}
          </span>
          <span className="rounded bg-slate-100 px-1.5 py-0.5 text-[10px] font-medium leading-none text-slate-600 dark:bg-slate-800 dark:text-slate-300">
            {code}
          </span>
        </div>
        <div className="text-xs text-slate-500 dark:text-slate-400">{subtitle}</div>
      </div>
      <div className="flex-1" />
      {active ? (
        <span className="rounded bg-blue-50 px-2 py-1 text-xs font-medium text-blue-700 dark:bg-blue-900/40 dark:text-blue-200">
          {$at("In use")}
        </span>
      ) : (
        <Button size="XS" theme="light" text={$at("Use")} onClick={() => onUse(code)} />
      )}
      {!builtIn && onDelete ? (
        <Button
          size="XS"
          theme="lightDanger"
          text={$at("Delete")}
          onClick={() => onDelete(code)}
        />
      ) : null}
    </div>
  );
}
