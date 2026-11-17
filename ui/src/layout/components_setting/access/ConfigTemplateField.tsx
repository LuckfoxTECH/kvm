import { useReactAt } from "i18n-auto-extractor/react";

import { Button } from "@components/Button";
import { TextAreaWithLabel } from "@components/TextArea";

type ConfigTemplateFieldProps = {
  label: string;
  template: string;
  value: string;
  onChange: (value: string) => void;
  rows?: number;
  readOnly?: boolean;
  description?: string;
};

// Textarea for file-based tunnel configuration. While the field is empty the
// template is shown as a placeholder and can be inserted with one click, so
// users always have a working reference to start from.
export function ConfigTemplateField({
  label,
  template,
  value,
  onChange,
  rows = 10,
  readOnly = false,
  description,
}: ConfigTemplateFieldProps) {
  const { $at } = useReactAt();
  const isEmpty = value.trim() === "";

  return (
    <div className="space-y-2">
      <TextAreaWithLabel
        label={label}
        description={description}
        placeholder={template}
        value={value}
        rows={rows}
        readOnly={readOnly}
        onChange={e => onChange(e.target.value)}
      />
      {!readOnly && isEmpty && (
        <div className="flex items-center gap-x-2">
          <Button
            size="SM"
            theme="light"
            text={$at("Insert template")}
            onClick={() => onChange(template)}
          />
          <span className="text-xs text-neutral-500">
            {$at("The example above uses placeholder values, adjust them before starting.")}
          </span>
        </div>
      )}
    </div>
  );
}

export default ConfigTemplateField;
