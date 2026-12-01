import { type ComponentProps, useState } from "react";
import { LuEye, LuEyeOff } from "react-icons/lu";

import { InputFieldWithLabel } from "@components/InputField";

type PasswordFieldProps = Omit<
  ComponentProps<typeof InputFieldWithLabel>,
  "type" | "TrailingElm"
>;

// A password that cannot be read back is a password typo waiting to lock the
// owner out, so every password input gets a toggle for the plain text.
export function PasswordField({ ...props }: PasswordFieldProps) {
  const [visible, setVisible] = useState(false);

  return (
    <InputFieldWithLabel
      {...props}
      type={visible ? "text" : "password"}
      TrailingElm={
        <button
          type="button"
          tabIndex={-1}
          aria-label={visible ? "Hide password" : "Show password"}
          onClick={() => setVisible(value => !value)}
          className="pointer-events-auto flex cursor-pointer items-center text-slate-500 dark:text-[#ffffff]"
        >
          {visible ? <LuEye className="h-4 w-4" /> : <LuEyeOff className="h-4 w-4" />}
        </button>
      }
    />
  );
}
