import { useCallback, useEffect, useState } from "react";
import { CreateLoginScreen } from "./CreateLoginScreen";
import { CreateHomeScreen } from "./CreateHomeScreen";
import { IdentityScreen } from "./IdentityScreen";
import { HomeScreen } from "./HomeScreen";
import { identifyMember, whoami, type Member } from "./lib/api";

/** Which logged-out screen is showing: the login form or the separate
 * create-home form (PR-G7). Client-side view state; no router. */
type EntryView = "login" | "create";

/** Shown on the login screen after another browser changed the house key and
 * this browser's session was revoked (PR-H4). */
export const REKEYED_NOTICE =
  "The house key was changed. Log in with the new key.";

/**
 * App shell for the Party Line retro handset. It drives the entry flow: an
 * existing household logs in with its home number and key, or a new one goes
 * to the separate create-home screen (name + key, key shown only there), then
 * answers "who are you?" to establish a member identity scoped to that home.
 *
 * On load the app asks the backend who it is (whoami) so a browser with a valid
 * session cookie restores its logged-in home AND remembered member name without
 * re-entering the Home Number, House Key, or name (Req 18.3, 18.4). A member who
 * had already identified (remembered name present) lands straight on the home
 * screen; one who had only logged in lands on the "who are you?" step. A browser
 * without a valid session (401) sees the login screen (Req 18.5). "Leave Home"
 * (on the home screen) logs out and returns here with the local identity
 * cleared for this browser only (Req 18.7).
 */
export function App() {
  const [homeNumber, setHomeNumber] = useState<number | null>(null);
  // The home's display name for the header ("" for an unnamed home, PR-G7).
  const [homeName, setHomeName] = useState("");
  const [member, setMember] = useState<Member | null>(null);
  const [entryView, setEntryView] = useState<EntryView>("login");
  // A one-off notice for the login screen (PR-H4), cleared on the next entry.
  const [loginNotice, setLoginNotice] = useState<string | null>(null);
  // While true, the app is asking the backend whether this browser is already
  // logged in. Holding a dedicated "restoring" state avoids flashing the login
  // screen before whoami resolves (Req 18.4).
  const [restoring, setRestoring] = useState(true);

  // Restore session on mount. whoami reads the httpOnly session cookie (sent
  // automatically on this same-origin request). On success we restore the home
  // and, when a name was remembered on the session, re-resolve the member id so
  // a reload lands straight on the home screen (identifyMember is idempotent for
  // a returning (home, name) pair). Any failure — no session (401) or a failed
  // re-resolve — falls back cleanly to the login or identity screen.
  useEffect(() => {
    let cancelled = false;
    async function restore() {
      try {
        const session = await whoami();
        if (cancelled) {
          return;
        }
        setHomeNumber(session.homeNumber);
        setHomeName(session.homeName ?? "");
        const remembered = session.memberName.trim();
        if (remembered !== "") {
          try {
            const restored = await identifyMember(
              session.homeNumber,
              remembered,
            );
            if (!cancelled) {
              setMember(restored);
            }
          } catch {
            // Could not re-resolve the member id (e.g. a transient backend
            // error). Keep the restored home and let the "who are you?" step
            // pre-fill the remembered name — the member just re-confirms it.
          }
        }
      } catch {
        // No valid session: stay logged out and show the login screen.
      } finally {
        if (!cancelled) {
          setRestoring(false);
        }
      }
    }
    void restore();
    return () => {
      cancelled = true;
    };
  }, []);

  // Leave Home: drop the in-memory identity for THIS browser and return to the
  // login screen. The logout network call + cookie clear happen in HomeScreen;
  // this only resets the app's local state. Revocation is per-session by
  // construction, so another browser on the same home is untouched (Req 18.7).
  const handleLeaveHome = useCallback(() => {
    setMember(null);
    setHomeNumber(null);
    setHomeName("");
    setEntryView("login");
  }, []);

  // The house key was changed from another browser (PR-H4): this session was
  // revoked, so drop the local identity like Leave Home and explain why on
  // the login screen.
  const handleSessionRevoked = useCallback(() => {
    handleLeaveHome();
    setLoginNotice(REKEYED_NOTICE);
  }, [handleLeaveHome]);

  // Entering a home (login, or "Continue" after creating one) moves on to the
  // "who are you?" step. Create-home already logged this browser in (PR-1).
  const handleEntered = useCallback((number: number, name: string) => {
    setHomeNumber(number);
    setHomeName(name);
    setLoginNotice(null);
  }, []);

  const showLogin = useCallback(() => setEntryView("login"), []);
  const showCreate = useCallback(() => setEntryView("create"), []);

  // The home screen lays the phone, machine, and panels out wide (PR-G6); the
  // entry screens keep the narrower shell.
  const atHome = !restoring && homeNumber !== null && member !== null;

  return (
    <main
      className={
        atHome ? "party-line-shell party-line-shell--home" : "party-line-shell"
      }
    >
      <h1>Party Line</h1>
      <p className="tagline">Reach a place, not a person.</p>
      {restoring ? (
        <p className="restoring" role="status">
          Restoring your session&hellip;
        </p>
      ) : homeNumber === null ? (
        entryView === "create" ? (
          <CreateHomeScreen onCreated={handleEntered} onBack={showLogin} />
        ) : (
          <CreateLoginScreen
            onLoggedIn={handleEntered}
            onCreateHome={showCreate}
            notice={loginNotice ?? undefined}
          />
        )
      ) : member === null ? (
        <div className="auth">
          <IdentityScreen homeNumber={homeNumber} onIdentified={setMember} />
        </div>
      ) : (
        <HomeScreen
          member={member}
          homeName={homeName}
          onLeaveHome={handleLeaveHome}
          onHomeNameChange={setHomeName}
          onSessionRevoked={handleSessionRevoked}
        />
      )}
    </main>
  );
}
