import { useState, type FormEvent } from "react";
import { ApiError, login } from "./lib/api";
import { normalizeHouseKey } from "./lib/format";

interface CreateLoginScreenProps {
  /** Called with the home number (and its name, "" when unnamed) once login
   * succeeds, so the app can advance to the "who are you?" identity step. */
  onLoggedIn: (homeNumber: number, homeName: string) => void;
  /** Called when the member asks to create a home. The app switches to the
   * separate create-home screen; nothing is created from here (PR-G7). */
  onCreateHome: () => void;
  /** An optional notice shown above the form, e.g. why this browser was
   * logged out (PR-H4: the house key was changed elsewhere). */
  notice?: string;
}

/**
 * The first screen of Party Line: a login form only (PR-G7). An existing
 * household enters its home number and house key, then "Enter home". Below it a
 * "Create a home" button switches to the separate create-home screen, which
 * explains what a home is and asks for a name and key before anything is
 * created.
 */
export function CreateLoginScreen({
  onLoggedIn,
  onCreateHome,
  notice,
}: CreateLoginScreenProps) {
  const [homeNumber, setHomeNumber] = useState("");
  const [key, setKey] = useState("");
  const [loggingIn, setLoggingIn] = useState(false);
  const [loginError, setLoginError] = useState<string | null>(null);

  async function handleLogin(e: FormEvent) {
    e.preventDefault();
    setLoggingIn(true);
    setLoginError(null);
    // The key field accepts a grouped "13A4-B82F" display; strip the hyphen and
    // whitespace and uppercase to the canonical string the backend expects.
    const canonicalKey = normalizeHouseKey(key);
    try {
      const session = await login(Number(homeNumber), canonicalKey);
      onLoggedIn(session.homeNumber, session.homeName ?? "");
    } catch (err) {
      if (err instanceof ApiError) {
        setLoginError(err.message);
      } else {
        setLoginError("login failed");
      }
    } finally {
      setLoggingIn(false);
    }
  }

  return (
    <div className="auth">
      <section aria-labelledby="login-heading" className="auth-card">
        <h2 id="login-heading">Enter your home</h2>
        {notice && (
          <p className="login-notice" role="status">
            {notice}
          </p>
        )}
        <form onSubmit={handleLogin}>
          <label htmlFor="home-number">Home number</label>
          <input
            id="home-number"
            name="homeNumber"
            inputMode="numeric"
            autoComplete="off"
            value={homeNumber}
            onChange={(e) => setHomeNumber(e.target.value)}
            required
          />
          <label htmlFor="house-key">House key</label>
          <input
            id="house-key"
            name="key"
            inputMode="text"
            autoComplete="off"
            placeholder="13A4-B82F"
            value={key}
            onChange={(e) => setKey(e.target.value)}
            required
          />
          <button type="submit" disabled={loggingIn}>
            {loggingIn ? "Entering\u2026" : "Enter home"}
          </button>
        </form>
        {loginError && (
          <p className="auth-error" role="alert">
            {loginError}
          </p>
        )}
      </section>
      <p className="auth-alt">
        New here?{" "}
        <button type="button" className="link-button" onClick={onCreateHome}>
          Create a home
        </button>
      </p>
    </div>
  );
}
