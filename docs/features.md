# Features

What Party Line does, screen by screen. Back to the [README](../README.md).

Party Line rebuilds the shared household phone line with real-time browser audio. A call
doesn't ring a person. It rings a **home** (a place), and anyone who is present in that home can
pick up. When more than one housemate is on the call, they all share the same line, like an old
party line. A home has a single shared line, so a second caller gets a busy signal. When nobody
is home to answer, the answering machine plays the home's greeting and records a message.

## Homes and sessions

- **Homes, not people.** A home has a name, a random 5-digit number, and one shared house key
  of 8 hexadecimal characters (`0-9`, `A-F`), shown grouped as `XXXX-XXXX` (e.g. `13A4-B82F`).
  There are no per-person accounts. Only a hash of the key is stored.
- **Log in or create a home.** The first screen is a login form (home number and house key).
  **Create a home** opens a separate screen that explains what a home is and asks for a name
  (1–50 characters) and a house key, typed or filled with **Generate key**. After you create the
  home, that screen shows the new home number and the key with a copy button. Write the key
  down: the app never shows it again, and it isn't displayed anywhere inside the home. Creating
  a home logs that browser straight in.
- **Freeform identity.** After logging into a home, each member enters a freeform name
  (1–100 characters).
- **Live presence.** Who's "home" comes from live browser sessions, so presence shows who is
  actually there right now.
- **Session persistence.** A browser session survives reload. **Leave Home** logs that browser
  out of the home.

## Calls

- **Ring the whole house.** Dialing a home rings the line, and any present member can answer.
  The ring shows caller ID with the calling home's name and number.
- **Party line.** Several housemates can be on the same call.
- **Busy signal.** Each home has one shared line, so a second inbound call gets a busy signal.
- **Answering machine.** If the line rings out with no pickup, the caller's browser plays the
  home's greeting, records a message, and uploads it to the home's inbox.

## The home screen

The home screen is drawn as period hardware with CSS and inline SVG (no image files). A header
shows the home's name and number, your name, **Configure home**, and **Leave Home**. Status
messages (line state, busy, audio and microphone problems, voicemail progress) appear in one
status area under the header.

### Wall phone

A 1970s Touch-Tone wall phone based on the Western Electric 2554: a 12-key keypad on the body
and a handset on the side hook with a coiled cord. Lift the handset to go off the hook and hang
it up to end the call. Keys play their DTMF tones while held, whether clicked, tapped, or typed.
**Clear** erases the number, Backspace erases one digit, and **Call** dials. Lifting the handset
with a full 5-digit number entered dials it right away. Hanging up clears the number.

### Call sounds

The caller hears a North American ringback tone (440 + 480 Hz, 2 seconds on, 4 off) while the
other home rings. The home being called hears an electromechanical bell, synthesized in the
browser, in the same 2-on, 4-off cadence.

### Answering machine

A 1960s–70s tabletop machine with tape reels, a message lamp that blinks while there are
unplayed messages, and a message counter. Each message shows who called and when. You can play
a message (which marks it played) or delete it. The machine always shows the current outgoing
greeting: either "Custom greeting" with when it was recorded, or "Default greeting" with its
prompt text. You can play the greeting the way a caller hears it, record a new one (record,
preview, then save or discard), or switch back with **Use default**.

### Phone book

A spiral-bound address book of the home's saved contacts (name and home number), sorted
alphabetically with A–Z thumb tabs. Letters with no contacts are dimmed. You can add, edit, and
delete contacts, and tapping one dials it on the phone. Every member of the home sees changes
live.

### Presence strip

Above the devices, **Who's Home** shows a chip for each present member (yours is marked
"(you)"). **Who's On The Line** shows who is on the current call, or "Line's quiet" when nobody
is.

### Device tabs

On a wide screen the phone stays in a fixed left column, and folder tabs switch the right
column between the answering machine and the phone book. On a narrow screen a bottom tab bar
switches between Phone, Messages, and Phone book. It jumps to Phone when a call rings in or you
dial from the phone book. The answering-machine tab shows a badge with the number of unplayed
messages. Hidden devices keep running, so playback, recording, and live updates continue while
another tab is shown.

### Configure home

Rename the home, or change the house key. A new name appears in every member's header right
away and is used for caller ID. Changing the key requires the current key and a confirmation
step. It logs out every other browser in the home, and those browsers return to the login screen
with a notice. The home number never changes.

## Feature flow

1. **Log in.** Enter a home number and its house key (hyphen optional, case-insensitive).
2. **Create a home.** From the login screen, open **Create a home**, enter a name, and type or
   generate a house key. The screen shows the new home number and the key once, with a copy
   button, and logs the browser in.
3. **Identify.** Enter a freeform name (1–100 characters) for this session.
4. **Who's home.** The presence strip shows which members are present and who is on the line.
5. **Phone book.** Save the homes you call as contacts and tap one to dial it.
6. **Dial, ring, pick up, hang up.** Lift the handset and dial a home. The caller hears
   ringback, the other home's bell rings with caller ID, a present member answers, and either
   side can hang up.
7. **Party line.** More than one housemate can join the same call.
8. **Busy.** A second inbound call to a home whose line is in use gets a busy signal.
9. **Answering machine.** If the line rings out unanswered, the greeting plays and the caller
   can leave a recorded message. The home plays and deletes messages on its answering machine,
   and records or resets its outgoing greeting there.
10. **Configure home.** Rename the home or change its house key, which logs out the home's
    other browsers.
11. **Session persistence and Leave Home.** The session survives reload. **Leave Home** logs the
    browser out of the home.
