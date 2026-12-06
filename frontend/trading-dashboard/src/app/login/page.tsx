"use client";
import { useRouter } from "next/navigation";
import { useState, type InputHTMLAttributes } from "react";
import { api } from "@/lib/api";
import { setSession } from "@/lib/auth";

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

interface LoginForm {
  email: string;
  password: string;
  display_name: string;
}

export default function LoginPage() {
  const router = useRouter();
  const [mode, setMode] = useState<"login" | "register">("login");
  const [form, setForm] = useState<LoginForm>({ email: "", password: "", display_name: "" });
  const [errors, setErrors] = useState<Partial<LoginForm>>({});
  const [formError, setFormError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  function validate(): boolean {
    const e: Partial<LoginForm> = {};
    if (!EMAIL_RE.test(form.email)) e.email = "Enter a valid email address";
    if (form.password.length < (mode === "register" ? 8 : 1)) e.password = mode === "register" ? "Use at least 8 characters" : "Password is required";
    if (mode === "register" && !form.display_name.trim()) e.display_name = "Display name is required";
    setErrors(e);
    return Object.keys(e).length === 0;
  }

  async function submit(ev: React.FormEvent) {
    ev.preventDefault();
    setFormError(null);
    if (!validate()) return;
    setBusy(true);
    try {
      const resp =
        mode === "login"
          ? await api.login(form.email, form.password)
          : await api.register(form.email, form.display_name.trim(), form.password);
      setSession(resp);
      router.push("/overview");
    } catch (err: unknown) {
      setFormError((err as Error)?.message ?? "Authentication failed");
    } finally {
      setBusy(false);
    }
  }

  const set = (k: keyof LoginForm) => (e: React.ChangeEvent<HTMLInputElement>) => setForm((f) => ({ ...f, [k]: e.target.value }));
  const field = (id: keyof LoginForm, label: string, type: string, extra: InputHTMLAttributes<HTMLInputElement> = {}) => (
    <div>
      <label className="lbl" htmlFor={id}>
        {label}
      </label>
      <input
        id={id}
        className="field"
        type={type}
        value={form[id]}
        onChange={set(id)}
        aria-invalid={!!errors[id]}
        aria-describedby={errors[id] ? `${id}-err` : undefined}
        {...extra}
      />
      {errors[id] && (
        <p id={`${id}-err`} className="mt-1 text-down">
          {errors[id]}
        </p>
      )}
    </div>
  );

  return (
    <div className="flex min-h-dvh items-center justify-center p-4">
      <form onSubmit={submit} noValidate className="pane w-[min(360px,100%)] gap-3 p-4">
        <div>
          <div className="font-semibold tracking-[0.18em]">TICKR</div>
          <div className="text-fg-faint">Simulated markets · paper trading</div>
        </div>
        {field("email", "Email", "email", { autoComplete: "email", autoFocus: true })}
        {mode === "register" && field("display_name", "Display name", "text", { autoComplete: "name" })}
        {field("password", "Password", "password", { autoComplete: mode === "login" ? "current-password" : "new-password" })}
        {formError && (
          <p role="alert" className="text-down">
            {formError}
          </p>
        )}
        <button className="btn btn-primary !h-8" disabled={busy} type="submit">
          {busy ? "Working…" : mode === "login" ? "Sign in" : "Create account"}
        </button>
        <button
          type="button"
          className="text-left text-accent cursor-pointer"
          onClick={() => {
            setMode(mode === "login" ? "register" : "login");
            setErrors({});
            setFormError(null);
          }}
        >
          {mode === "login" ? "Create a simulated account" : "Have an account? Sign in"}
        </button>
        {mode === "register" && <p className="text-fg-faint">New accounts are funded by the backend with simulated INR and USD balances.</p>}
      </form>
    </div>
  );
}
