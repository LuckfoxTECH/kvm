import {
  ActionFunctionArgs,
  Form,
  redirect,
  useActionData,
  useNavigation,
} from "react-router-dom";
import { useState } from "react";
import { LuEye, LuEyeOff } from "react-icons/lu";
import { $at } from "i18n-auto-extractor";

import SimpleNavbar from "@components/SimpleNavbar";
import Container from "@components/Container";
import Fieldset from "@components/Fieldset";
import { InputFieldWithLabel } from "@components/InputField";
import { Button } from "@components/Button";
import LogoLuckfox from "@/assets/logo-luckfox.png";
import { DEVICE_API } from "@/ui.config";
import { DeviceStatus } from "@routes/login_page/index";
import { secondFactorCredential } from "@/utils/secondFactor";

import api from "../api";
import ExtLink from "../components/ExtLink";
import { useLanguageSettings } from "./login_page/useLocalAuth";

const loader = async () => {
  const res = await api
    .GET(`${DEVICE_API}/device/status`)
    .then(res => res.json() as Promise<DeviceStatus>);

  if (!res.isSetup) return redirect("/mode");

  const deviceRes = await api.GET(`${DEVICE_API}/device`);
  if (deviceRes.ok) return redirect("/");
  return null;
};

const action = async ({ request }: ActionFunctionArgs) => {
  const formData = await request.formData();
  const password = formData.get("password");
  const code = formData.get("code");
  const challenge = formData.get("challenge");

  try {
    // Second step: the challenge issued with the password is the credential now,
    // the password is not sent again. A non numeric answer is a recovery code.
    if (code !== null && challenge !== null) {
      const body = { challenge, ...secondFactorCredential(String(code)) };
      const response = await api.POST(`${DEVICE_API}/auth/login-local/totp`, body);

      if (response.ok) return redirect("/");

      const data = await response.json().catch(() => ({}) as { error?: string });
      if (
        response.status === 400 ||
        data.error === "Login attempt expired, please sign in again"
      ) {
        return { error: $at(data.error || "Invalid code") };
      }
      return {
        error: $at(data.error || "Invalid code"),
        totpRequired: true,
        challenge,
      };
    }

    const response = await api.POST(`${DEVICE_API}/auth/login-local`, { password });
    const data = await response
      .json()
      .catch(
        () => ({}) as { totpRequired?: boolean; challenge?: string; error?: string },
      );

    if (response.ok) {
      if (data.totpRequired) {
        return { totpRequired: true, challenge: data.challenge };
      }
      return redirect("/");
    }

    return { error: data.error ? $at(data.error) : $at("Invalid password") };
  } catch (error) {
    console.error(error);
    return {
      error: $at("An error occurred while logging in"),
      ...(code !== null && challenge !== null ? { totpRequired: true, challenge } : {}),
    };
  }
};

export default function LoginLocalRoute() {
  const actionData = useActionData() as {
    error?: string;
    totpRequired?: boolean;
    challenge?: string;
  };
  const [showPassword, setShowPassword] = useState(false);
  // The login page is the first thing a fresh browser sees, and it renders
  // before there is any session. This hook asks the device which language to
  // use and applies it, so the labels are not stuck in English.
  const { $at } = useLanguageSettings();
  const needsCode = Boolean(actionData?.totpRequired);
  const navigation = useNavigation();
  const requestPending = navigation.state !== "idle";

  return (
    <>
      <div className="grid min-h-screen grid-rows-(--grid-layout)">
        <SimpleNavbar />
        <Container>
          <div className="flex h-full w-full items-center justify-center">
            <div className="-mt-32 max-w-2xl space-y-8">
              <div className="flex items-center justify-center">
                <img
                  src={LogoLuckfox}
                  alt=""
                  className="-ml-4 hidden h-[32px] dark:block"
                />
                <img src={LogoLuckfox} alt="" className="-ml-4 h-[32px] dark:hidden" />
              </div>

              <div className="space-y-2 text-center">
                <h1 className="text-4xl font-semibold text-black dark:text-white">
                  {needsCode
                    ? $at("Two-Factor Verification")
                    : $at("Welcome back to KVM")}
                </h1>
                <p className="font-medium text-slate-600 dark:text-[#ffffff]">
                  {needsCode
                    ? $at("Enter the code shown by your authenticator app.")
                    : $at("Enter your password to access your KVM.")}
                </p>
              </div>

              <Fieldset className="space-y-12">
                {needsCode ? (
                  <Form method="POST" className="mx-auto max-w-sm space-y-4">
                    <input
                      type="hidden"
                      name="challenge"
                      value={actionData?.challenge ?? ""}
                    />
                    <div className="space-y-4">
                      <InputFieldWithLabel
                        label={$at("Verification Code")}
                        name="code"
                        placeholder={$at("6-digit code, or a recovery code")}
                        autoComplete="one-time-code"
                        autoFocus
                        error={actionData?.error}
                      />
                      <p className="text-xs text-slate-500 dark:text-[#ffffff]">
                        {$at(
                          "Enter a code from your authenticator app, or one of your recovery codes.",
                        )}
                      </p>
                    </div>

                    <Button
                      size="LG"
                      theme="primary"
                      fullWidth
                      type="submit"
                      disabled={requestPending}
                      text={$at("Verify")}
                      textAlign="center"
                    />

                    <div className="mt-4 flex justify-start text-xs text-slate-500 dark:text-[#ffffff]">
                      <a href="/login-local" className="hover:underline">
                        {$at("Use your password instead")}
                      </a>
                    </div>
                  </Form>
                ) : (
                  <Form method="POST" className="mx-auto max-w-sm space-y-4">
                    <div className="space-y-4">
                      <InputFieldWithLabel
                        label={$at("Password")}
                        type={showPassword ? "text" : "password"}
                        name="password"
                        placeholder={$at("Enter your password")}
                        autoFocus
                        error={actionData?.error}
                        TrailingElm={
                          showPassword ? (
                            <div
                              onClick={() => setShowPassword(false)}
                              className="pointer-events-auto"
                            >
                              <LuEye className="h-4 w-4 cursor-pointer text-slate-500 dark:text-[#ffffff]" />
                            </div>
                          ) : (
                            <div
                              onClick={() => setShowPassword(true)}
                              className="pointer-events-auto"
                            >
                              <LuEyeOff className="h-4 w-4 cursor-pointer text-slate-500 dark:text-[#ffffff]" />
                            </div>
                          )
                        }
                      />
                    </div>

                    <Button
                      size="LG"
                      theme="primary"
                      fullWidth
                      type="submit"
                      disabled={requestPending}
                      text={$at("Log In")}
                      textAlign="center"
                    />

                    <div className="mt-4 flex justify-start text-xs text-slate-500 dark:text-[#ffffff]">
                      <ExtLink
                        href="https://wiki.luckfox.com/intro"
                        className="hover:underline"
                      >
                        {$at("Forgot password?")}
                      </ExtLink>
                    </div>
                  </Form>
                )}
              </Fieldset>
            </div>
          </div>
        </Container>
      </div>
    </>
  );
}

LoginLocalRoute.loader = loader;
LoginLocalRoute.action = action;
