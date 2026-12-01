import { useEffect, useState } from "react";
import { useLoaderData, useRevalidator } from "react-router-dom";
import { useReactAt } from "i18n-auto-extractor/react";
import QRCode from "qrcode";

import { Button } from "@components/Button";
import { InputFieldWithLabel } from "@components/InputField";
import { PasswordField } from "@components/PasswordField";
import api from "@/api";
import notifications from "@/notifications";
import { useLocalAuthModalStore } from "@/hooks/stores";
import { secondFactorCredential } from "@/utils/secondFactor";
import { copyTextToClipboard } from "@/utils/clipboard";
import { clearDevUnlockTicket } from "@/utils/devModeUnlock";

interface TotpSetupResponse {
  otpauthUrl: string;
  secret: string;
  deviceTime: string;
}

export function Dialog({ onClose }: { onClose: () => void }) {
  const { $at } = useReactAt();
  const {
    modalView,
    setModalView,
    requestPending,
    setRequestPending,
    recoveryCodes,
    setRecoveryCodes,
  } = useLocalAuthModalStore();
  const [error, setError] = useState<string | null>(null);
  // Keep the setup secret only while its enrollment is in progress.
  const [totpSetup, setTotpSetup] = useState<TotpSetupResponse | null>(null);
  const revalidator = useRevalidator();
  const loaderData = useLoaderData() as { totpEnabled?: boolean } | null;
  const totpEnabled = Boolean(loaderData?.totpEnabled);

  const closeDialog = () => {
    if (!useLocalAuthModalStore.getState().requestPending) onClose();
  };

  const runAuthRequest = async (request: () => Promise<void>, failureMessage: string) => {
    if (useLocalAuthModalStore.getState().requestPending) return;
    setRequestPending(true);
    setError(null);
    try {
      await request();
    } catch (error) {
      console.error(error);
      setError(failureMessage);
    } finally {
      setRequestPending(false);
    }
  };

  useEffect(() => {
    if (!requestPending && recoveryCodes.length === 0) return;
    const preventUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
      event.returnValue = "";
    };
    window.addEventListener("beforeunload", preventUnload);
    return () => window.removeEventListener("beforeunload", preventUnload);
  }, [requestPending, recoveryCodes.length]);

  const handleCreatePassword = async (password: string, confirmPassword: string) => {
    if (password === "") {
      setError("Please enter a password");
      return;
    }

    if (password !== confirmPassword) {
      setError("Passwords do not match");
      return;
    }

    await runAuthRequest(async () => {
      const res = await api.POST("/auth/password-local", { password });
      if (res.ok) {
        clearDevUnlockTicket();
        setModalView("creationSuccess");
        // The rest of the app needs to revalidate the device authMode
        revalidator.revalidate();
      } else {
        const data = await res.json();
        setError(
          data.error
            ? $at(data.error)
            : $at("An error occurred while setting the password"),
        );
      }
    }, $at("An error occurred while setting the password"));
  };

  const handleUpdatePassword = async (
    oldPassword: string,
    newPassword: string,
    confirmNewPassword: string,
  ) => {
    if (newPassword !== confirmNewPassword) {
      setError($at("Passwords do not match"));
      return;
    }

    if (oldPassword === "") {
      setError($at("Please enter your old password"));
      return;
    }

    if (newPassword === "") {
      setError($at("Please enter a new password"));
      return;
    }

    await runAuthRequest(async () => {
      const res = await api.PUT("/auth/password-local", {
        oldPassword,
        newPassword,
      });

      if (res.ok) {
        clearDevUnlockTicket();
        setModalView("updateSuccess");
        // The rest of the app needs to revalidate the device authMode
        revalidator.revalidate();
      } else {
        const data = await res.json();
        setError(data.error || $at("An error occurred while changing the password"));
      }
    }, $at("An error occurred while changing the password"));
  };

  const handleDeletePassword = async (password: string, code: string) => {
    if (password === "") {
      setError($at("Please enter your current password"));
      return;
    }

    if (totpEnabled && code.trim() === "") {
      setError($at("Please enter a code"));
      return;
    }

    await runAuthRequest(async () => {
      // Turning the password off turns the second factor off with it, so the
      // device requires a code in the same request.
      const res = await api.DELETE("/auth/local-password", {
        password,
        ...(totpEnabled ? secondFactorCredential(code) : {}),
      });
      if (res.ok) {
        clearDevUnlockTicket();
        setModalView("deleteSuccess");
        // The rest of the app needs to revalidate the device authMode
        revalidator.revalidate();
      } else {
        const data = await res.json();
        setError(data.error || $at("An error occurred while disabling the password"));
      }
    }, $at("An error occurred while disabling the password"));
  };

  const handleTotpEnable = async (password: string) => {
    if (password === "") {
      setError($at("Please enter your password"));
      return;
    }

    await runAuthRequest(async () => {
      const res = await api.POST("/auth/totp/setup", { password });
      if (res.ok) {
        const data = (await res.json()) as TotpSetupResponse;
        setTotpSetup(data);
        setModalView("totpActivate");
      } else {
        const data = await res.json();
        setError(data.error || $at("An error occurred while starting two-factor setup"));
      }
    }, $at("An error occurred while starting two-factor setup"));
  };

  const handleTotpActivate = async (code: string) => {
    if (code.trim() === "") {
      setError($at("Please enter the code from your authenticator app"));
      return;
    }

    await runAuthRequest(async () => {
      const res = await api.POST("/auth/totp/activate", { code: code.trim() });
      if (res.ok) {
        const data = await res.json();
        clearDevUnlockTicket();
        setRecoveryCodes((data.recoveryCodes as string[]) || []);
        setTotpSetup(null);
        setModalView("totpRecoveryCodes");
        revalidator.revalidate();
      } else {
        const data = await res.json();
        setError(data.error || $at("Invalid code"));
      }
    }, $at("An error occurred while verifying the code"));
  };

  const handleTotpDisable = async (code: string) => {
    if (code.trim() === "") {
      setError($at("Please enter a code"));
      return;
    }

    await runAuthRequest(async () => {
      const res = await api.DELETE("/auth/totp", secondFactorCredential(code));
      if (res.ok) {
        clearDevUnlockTicket();
        setModalView("totpDisableSuccess");
        revalidator.revalidate();
      } else {
        const data = await res.json();
        setError(data.error || $at("Invalid code"));
      }
    }, $at("An error occurred while disabling two-factor authentication"));
  };

  const copyToClipboard = async (text: string) => {
    try {
      await copyTextToClipboard(text);
      notifications.success($at("Copied"));
    } catch {
      notifications.error($at("Failed to copy"));
    }
  };

  return (
    <div
      aria-busy={requestPending}
      onKeyUp={e => e.stopPropagation()}
      onKeyDown={e => {
        e.stopPropagation();
      }}
    >
      <fieldset disabled={requestPending} className="min-w-0 border-0 p-0">
        {modalView === "createPassword" && (
          <CreatePasswordModal
            onSetPassword={handleCreatePassword}
            onCancel={closeDialog}
            error={error}
          />
        )}

        {modalView === "deletePassword" && (
          <DeletePasswordModal
            onDeletePassword={handleDeletePassword}
            onCancel={closeDialog}
            error={error}
            totpEnabled={totpEnabled}
          />
        )}

        {modalView === "updatePassword" && (
          <UpdatePasswordModal
            onUpdatePassword={handleUpdatePassword}
            onCancel={closeDialog}
            error={error}
          />
        )}

        {modalView === "creationSuccess" && (
          <SuccessModal
            headline={$at("Password Set Successfully")}
            description={$at(
              "You've successfully set up local device protection. Your device is now secure against unauthorized local access.",
            )}
            onClose={closeDialog}
          />
        )}

        {modalView === "deleteSuccess" && (
          <SuccessModal
            headline={$at("Password Protection Disabled")}
            description={$at(
              "You've successfully disabled the password protection for local access. Remember, your device is now less secure.",
            )}
            onClose={closeDialog}
          />
        )}

        {modalView === "updateSuccess" && (
          <SuccessModal
            headline={$at("Password Updated Successfully")}
            description={$at(
              "You've successfully changed your local device protection password. Make sure to remember your new password for future access.",
            )}
            onClose={closeDialog}
          />
        )}

        {modalView === "totpEnable" && (
          <EnableTotpModal
            onEnable={handleTotpEnable}
            onCancel={closeDialog}
            error={error}
          />
        )}

        {modalView === "totpActivate" &&
          (totpSetup ? (
            <ActivateTotpModal
              setup={totpSetup}
              onActivate={handleTotpActivate}
              onCancel={closeDialog}
              onCopy={copyToClipboard}
              error={error}
            />
          ) : (
            // The setup response only lives in this page's memory. A reload or a
            // modal reopened later has to start the enrollment over.
            <EnableTotpModal
              onEnable={handleTotpEnable}
              onCancel={closeDialog}
              error={error}
            />
          ))}

        {modalView === "totpRecoveryCodes" && (
          <RecoveryCodesModal
            codes={recoveryCodes}
            onClose={() => {
              if (useLocalAuthModalStore.getState().requestPending) return;
              setRecoveryCodes([]);
              setModalView("createPassword");
              onClose();
            }}
            onCopy={copyToClipboard}
          />
        )}

        {modalView === "totpDisable" && (
          <DisableTotpModal
            onDisable={handleTotpDisable}
            onCancel={closeDialog}
            error={error}
          />
        )}

        {modalView === "totpDisableSuccess" && (
          <SuccessModal
            headline={$at("Two-Factor Authentication Disabled")}
            description={$at(
              "Two-factor authentication is disabled. Your password is still required for local access.",
            )}
            onClose={closeDialog}
          />
        )}
      </fieldset>
    </div>
  );
}

function CreatePasswordModal({
  onSetPassword,
  onCancel,
  error,
}: {
  onSetPassword: (password: string, confirmPassword: string) => void;
  onCancel: () => void;
  error: string | null;
}) {
  const { $at } = useReactAt();
  const [password, setPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Local Device Protection")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Create a password to protect your device from unauthorized local access.",
          )}
        </p>
      </div>
      <form
        className="w-full space-y-4"
        onSubmit={e => {
          e.preventDefault();
        }}
      >
        <PasswordField
          label={$at("New Password")}
          placeholder={$at("Enter a strong password")}
          value={password}
          autoFocus
          onChange={e => setPassword(e.target.value)}
        />
        <PasswordField
          label={$at("Confirm New Password")}
          placeholder={$at("Re-enter your password")}
          value={confirmPassword}
          onChange={e => setConfirmPassword(e.target.value)}
        />

        <div className="flex gap-x-2">
          <Button
            size="SM"
            theme="primary"
            text={$at("Secure Device")}
            onClick={() => onSetPassword(password, confirmPassword)}
          />
          <Button size="SM" theme="light" text={$at("Not Now")} onClick={onCancel} />
        </div>
        {error && <p className="text-sm text-red-500">{error}</p>}
      </form>
    </div>
  );
}

function DeletePasswordModal({
  onDeletePassword,
  onCancel,
  error,
  totpEnabled,
}: {
  onDeletePassword: (password: string, code: string) => void;
  onCancel: () => void;
  error: string | null;
  totpEnabled: boolean;
}) {
  const { $at } = useReactAt();
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Disable Local Device Protection")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at("Enter your current password to disable local device protection")}
        </p>
      </div>
      <PasswordField
        label={$at("Current Password")}
        placeholder={$at("Enter your current password")}
        value={password}
        onChange={e => setPassword(e.target.value)}
      />
      {totpEnabled && (
        <InputFieldWithLabel
          label={$at("Code or Recovery Code")}
          placeholder={$at("6-digit code, or a recovery code")}
          autoComplete="one-time-code"
          value={code}
          onChange={e => setCode(e.target.value)}
        />
      )}
      <div className="flex gap-x-2">
        <Button
          size="SM"
          theme="danger"
          text={$at("Disable Protection")}
          onClick={() => onDeletePassword(password, code)}
        />
        <Button size="SM" theme="light" text={$at("Cancel")} onClick={onCancel} />
      </div>
      {error && <p className="text-sm text-red-500">{error}</p>}
    </div>
  );
}

function UpdatePasswordModal({
  onUpdatePassword,
  onCancel,
  error,
}: {
  onUpdatePassword: (
    oldPassword: string,
    newPassword: string,
    confirmNewPassword: string,
  ) => void;
  onCancel: () => void;
  error: string | null;
}) {
  const { $at } = useReactAt();
  const [oldPassword, setOldPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmNewPassword, setConfirmNewPassword] = useState("");

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Change Local Device Password")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Enter your current password and a new password to update your local device protection",
          )}
        </p>
      </div>
      <form
        className="w-full space-y-4"
        onSubmit={e => {
          e.preventDefault();
        }}
      >
        <PasswordField
          label={$at("Current Password")}
          placeholder={$at("Enter your current password")}
          value={oldPassword}
          onChange={e => setOldPassword(e.target.value)}
        />
        <PasswordField
          label={$at("New Password")}
          placeholder={$at("Enter a new strong password")}
          value={newPassword}
          onChange={e => setNewPassword(e.target.value)}
        />
        <PasswordField
          label={$at("Confirm New Password")}
          placeholder={$at("Re-enter your new password")}
          value={confirmNewPassword}
          onChange={e => setConfirmNewPassword(e.target.value)}
        />
        <div className="flex gap-x-2">
          <Button
            size="SM"
            theme="primary"
            text={$at("Update Password")}
            onClick={() => onUpdatePassword(oldPassword, newPassword, confirmNewPassword)}
          />
          <Button size="SM" theme="light" text={$at("Cancel")} onClick={onCancel} />
        </div>
        {error && <p className="text-sm text-red-500">{error}</p>}
      </form>
    </div>
  );
}

function SuccessModal({
  headline,
  description,
  onClose,
}: {
  headline: string;
  description: string;
  onClose: () => void;
}) {
  const { $at } = useReactAt();
  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div className="space-y-4">
        <div>
          <h2 className="text-lg font-semibold dark:text-white">{headline}</h2>
          <p className="text-sm text-slate-600 dark:text-[#ffffff]">{description}</p>
        </div>
        <Button size="SM" theme="primary" text={$at("Close")} onClick={onClose} />
      </div>
    </div>
  );
}

function EnableTotpModal({
  onEnable,
  onCancel,
  error,
}: {
  onEnable: (password: string) => void;
  onCancel: () => void;
  error: string | null;
}) {
  const { $at } = useReactAt();
  const [password, setPassword] = useState("");

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Two-Factor Authentication")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Confirm your password to pair an authenticator app. After that, every local login asks for a code from it as well.",
          )}
        </p>
      </div>
      <form
        className="w-full space-y-4"
        onSubmit={e => {
          e.preventDefault();
        }}
      >
        <PasswordField
          label={$at("Current Password")}
          placeholder={$at("Enter your current password")}
          value={password}
          autoFocus
          onChange={e => setPassword(e.target.value)}
        />
        <div className="flex gap-x-2">
          <Button
            size="SM"
            theme="primary"
            text={$at("Continue")}
            onClick={() => onEnable(password)}
          />
          <Button size="SM" theme="light" text={$at("Cancel")} onClick={onCancel} />
        </div>
        {error && <p className="text-sm text-red-500">{error}</p>}
      </form>
    </div>
  );
}

function ActivateTotpModal({
  setup,
  onActivate,
  onCancel,
  onCopy,
  error,
}: {
  setup: TotpSetupResponse;
  onActivate: (code: string) => void;
  onCancel: () => void;
  onCopy: (text: string) => void;
  error: string | null;
}) {
  const { $at } = useReactAt();
  const [code, setCode] = useState("");
  const [qrDataUrl, setQrDataUrl] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    QRCode.toDataURL(setup.otpauthUrl, {
      margin: 1,
      width: 220,
      errorCorrectionLevel: "M",
    })
      .then(url => {
        if (!cancelled) setQrDataUrl(url);
      })
      .catch(err => {
        // The setup key below is still enough to enroll by hand.
        console.error("failed to render the otpauth QR code", err);
      });
    return () => {
      cancelled = true;
    };
  }, [setup.otpauthUrl]);

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Scan the QR code")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Scan this with your authenticator app, or add the account manually with the key below. Then type the six digit code it shows.",
          )}
        </p>
      </div>

      {qrDataUrl && (
        <div className="flex w-full justify-center">
          <img
            src={qrDataUrl}
            alt={$at("Two-factor setup QR code")}
            className="h-[220px] w-[220px] rounded-md bg-white p-1"
          />
        </div>
      )}

      <div className="w-full space-y-2">
        <div className="text-xs font-medium tracking-wide text-slate-500 uppercase dark:text-slate-400">
          {$at("Setup Key")}
        </div>
        <div className="flex items-center gap-x-2">
          <code className="flex-1 rounded-md bg-slate-100 px-3 py-2 font-mono text-sm break-all text-slate-900 dark:bg-slate-800 dark:text-white">
            {setup.secret}
          </code>
          <Button
            size="SM"
            theme="light"
            text={$at("Copy")}
            onClick={() => onCopy(setup.secret)}
          />
        </div>
        {/* A phone whose clock is off produces codes the device rejects, so the
            device time is shown to be compared against the phone. */}
        <div className="text-xs text-slate-500 dark:text-slate-400">
          {$at("Device Time")}: {setup.deviceTime}
        </div>
        <details className="w-full text-xs text-slate-500 dark:text-slate-400">
          <summary className="cursor-pointer">{$at("Show otpauth link")}</summary>
          <div className="mt-2 flex items-start gap-x-2">
            <code className="flex-1 rounded-md bg-slate-100 px-3 py-2 font-mono break-all dark:bg-slate-800 dark:text-white">
              {setup.otpauthUrl}
            </code>
            <Button
              size="SM"
              theme="light"
              text={$at("Copy")}
              onClick={() => onCopy(setup.otpauthUrl)}
            />
          </div>
        </details>
      </div>

      <form
        className="w-full space-y-4"
        onSubmit={e => {
          e.preventDefault();
        }}
      >
        <InputFieldWithLabel
          label={$at("Verification Code")}
          placeholder={$at("6-digit code from your app")}
          inputMode="numeric"
          autoComplete="one-time-code"
          maxLength={6}
          autoFocus
          value={code}
          onChange={e => setCode(e.target.value)}
        />
        <div className="flex gap-x-2">
          <Button
            size="SM"
            theme="primary"
            text={$at("Enable Two-Factor Authentication")}
            onClick={() => onActivate(code)}
          />
          <Button size="SM" theme="light" text={$at("Cancel")} onClick={onCancel} />
        </div>
        {error && <p className="text-sm text-red-500">{error}</p>}
      </form>
    </div>
  );
}

function RecoveryCodesModal({
  codes,
  onClose,
  onCopy,
}: {
  codes: string[];
  onClose: () => void;
  onCopy: (text: string) => void;
}) {
  const { $at } = useReactAt();

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Save your recovery codes")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Each code logs you in once if the authenticator app is unavailable. They are shown only now and cannot be recovered later.",
          )}
        </p>
      </div>

      <div className="grid w-full grid-cols-2 gap-2 rounded-md bg-slate-100 p-3 font-mono text-sm text-slate-900 dark:bg-slate-800 dark:text-white">
        {codes.map(code => (
          <span key={code}>{code}</span>
        ))}
      </div>

      <div className="flex gap-x-2">
        <Button
          size="SM"
          theme="light"
          text={$at("Copy All")}
          onClick={() => onCopy(codes.join("\n"))}
        />
        <Button
          size="SM"
          theme="primary"
          text={$at("I have saved them")}
          onClick={onClose}
        />
      </div>
    </div>
  );
}

function DisableTotpModal({
  onDisable,
  onCancel,
  error,
}: {
  onDisable: (code: string) => void;
  onCancel: () => void;
  error: string | null;
}) {
  const { $at } = useReactAt();
  const [code, setCode] = useState("");

  return (
    <div className="flex w-full max-w-lg flex-col items-start justify-start space-y-4 text-left">
      <div>
        <h2 className="text-lg font-semibold dark:text-white">
          {$at("Disable Two-Factor Authentication")}
        </h2>
        <p className="text-sm text-slate-600 dark:text-[#ffffff]">
          {$at(
            "Enter a code from your authenticator app, or one of your recovery codes, to turn the second factor off.",
          )}
        </p>
      </div>
      <form
        className="w-full space-y-4"
        onSubmit={e => {
          e.preventDefault();
        }}
      >
        <InputFieldWithLabel
          label={$at("Code or Recovery Code")}
          placeholder={$at("6-digit code, or a recovery code like ab12c-de34f")}
          autoFocus
          value={code}
          onChange={e => setCode(e.target.value)}
        />
        <div className="flex gap-x-2">
          <Button
            size="SM"
            theme="danger"
            text={$at("Disable Two-Factor Authentication")}
            onClick={() => onDisable(code)}
          />
          <Button size="SM" theme="light" text={$at("Cancel")} onClick={onCancel} />
        </div>
        {error && <p className="text-sm text-red-500">{error}</p>}
      </form>
    </div>
  );
}
