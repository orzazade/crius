# Owner queue: design

The mod draws one list: what waits on the owner. Approved mockup (owner 10-30, "sounds perfect the design"):
`~/.crius/state/crius/owner-queue-mockup.html`, screen 1 (pane beside the chat) and screen 2 (band and `/waiting`).
Owner update 10-30 ~14:00: all four places at once, and every item has its own free-text answer field.
Owner update 11-05 ("footer takes too much space, we dont need this orange waiting box"): the band above the prompt is
gone, and the status line is a short count with no names.

## Where it shows

All three read the same queue (`crius-queue list --json`, every 5 s) and say the same count. They show in Crius's tab
alone (the cmux surface `~/.crius/roles/crius.lead.json` names); other sessions in the folder load the mod and stay off.
An off mod looks again every 5 s, since crius-hook may write the role file after the mod started.

| Place | What it shows |
| --- | --- |
| Pane beside the chat (`Waiting on you`) | head with count, cards oldest first, "Answered today" at the bottom |
| Status line | `⚑ N waiting on you`, or `✓ nothing waits on you` at 0, plus ` · N held` when asks are held; no names. `⚑ owner queue FAILED: …` when the read fails. Unread GOAL blocks are left out: they are Crius's own concern (its digest), and the pane and `/waiting` say them |
| `/waiting` | the list as text; `/waiting 2 <any text>` answers item 2 of the list drawn now (sent by its id). When the list `/waiting` printed is no longer the one drawn, nothing is recorded and the list is printed again. A refused answer is said in the reply, not again as a toast |

The pane opens by itself where the terminal docks it (fullscreen, from about 110-144 columns). Below that it waits,
and `/waiting` carries everything (the status line keeps the count).

## A card

```
1  Restart Chrome                                Mac · 4h
   Do        Quit Chrome fully, then open it again.
   Why you   Crius never drives your Chrome.
   Unblocks  Browser checks
   [ Done ]  [ Remind me at 18:00 ]
   Your own answer…                                  send
```

- Number (accent), title (bold), `from · age` (dim) on one row.
- Label column 10 cells wide, labels dim; the Do text in the main colour, Why you, Unblocks and Details in the soft
  colour. A GOAL row's title opens with the project's plain name; its Details are the questions its ask points to (a
  file section or a label, read in when the row opened, with the path it came from).
  A part the row does not have is left out, never drawn empty.
- Buttons: the row's options; the first is the primary one (accent). A row with no options has none.
- The free-text field is always there, under the buttons.
- Pressing a button or Enter in the field records the answer (`crius-queue answer`) and submits one line into the
  Crius chat: `[queue q2] <answer>`. A typed answer that asks back (ends in "?" or opens with what/why/how) keeps the
  card open, with a "You asked <question> (time)" line in the accent colour under Unblocks; a button always answers.
  A second answer to the same row is refused by the queue and shown as a toast. An answer the chat does
  not take is a toast too: recorded, with the line to type by hand.

Empty: a box (round border, the box colour) with `✓ Nothing waits on you.` (in the ok colour) and, dim, "Crius adds a row here when a lead
needs your call."

## Rows that close themselves, repeats, and T3 cards (B6)

- **What a row blocks**: a NEED-OWNER text names it with `unblocks: …` or `blocks: …` (both fill `unblocks`), shown
  as the Unblocks line and in the JSON.
- **The asker clears it**: a DONE or INFO line from the row's own project whose text opens with `[queue qN]` and then
  a clearing phrase (`no longer holds|needed|blocks|blocked|asks`, `not needed`, `unblocked`, `resolved`, `withdrawn`,
  `cancelled`), followed by the end of the line, `:`, `.` or a `,` that ends the line, closes row qN as `withdrawn`,
  its text the reason (`INFO quotes:m1 -> crius — [queue q156] no longer holds: …`). A tagged update or reply
  (`[queue q115] round 2 at …`, `[queue q5] unblocked partly, still need X`, `[queue q5] unblocked - still need X`), a
  tag further on, or one from another project closes nothing. A GOAL row is withdrawn when the block no longer asks it.
- **Asked again after an answer**: a NEED-OWNER or GOAL ask whose question (its Do, else its title) equals, after
  normalizing (lower case, `[queue qN]` tags out, punctuation as space; dates, times, commit shas, ticket numbers and
  labels such as Q1 stay), a row of the same project the owner answered less than 24 h before (`answeredBy` owner,
  or a Crius relay `owner: …`) opens no row. It is kept as state `repeat` with `repeatOf` and the earlier answer, and
  Crius posts the answer to the asker on the log it asked on: `ANSWER crius:lead -> <asker> — Repeat of [queue qN],
  answered <time>: <answer> (not opened again; recorded as qM)`; a log that is a copy of another machine's bus gets it
  on crius.log, for Crius to relay. A GOAL lead is answered back once per block; a rewritten block within the 24 h is
  answered back again.
- **Answered more than 24 h ago, or with other dates or times**: the same words a day later, or "down since 01:05"
  after "down since 08:10", may be a new event, so the ask opens as a normal row with `earlier: "you answered on
  <time>: <answer>"` (this match leaves dates and times out), shown as the Earlier line and on its card.
- **A post that fails** never fails the list read: the row's `told` is `not told: …`. The row is saved as
  `telling <time>` before the line is written, so a failed save after the write never posts it again. Both show under
  `untold`, each with its question; `crius-queue reopen <id>` turns such a repeat (or one the owner wants to decide
  again) into an open question with the earlier answer as `earlier`. `list --json` gives `repeats`, the all-time count
  (crius-score: no question asked twice). A row Crius closed itself (`settled: duplicate`) decided nothing and makes no
  repeat.
- **Cards in T3**: one Crius session in T3 runs `crius-queue cards --json`: the open rows not carded yet, each
  `{id, question, header, options: [{label, description}], unblocks, answer}`. `question` stands alone (who asks,
  what, what it unblocks), `header` is the project cut to 12 runes, `options` are 2 to 4 with one saying
  "recommended" or "my pick" first; a row with fewer than 2 gets `Done` and `Not now`. A row whose line names a .md
  question file that stands alone (docs/RULES.md §4) is carded from that file: its parts as the question, its choices as
  options, the pick marked "(Recommended)". crius-hook denies an AskUserQuestion that does not stand alone, so a card
  whose `questionFile` is set (the file is on the asker's machine, not this one) is asked only after reading that file. The session calls
  AskUserQuestion with those fields, then `crius-queue carded <id>` so no card is asked twice (a second `carded`
  changes nothing and says when it was carded). It records the pick with `crius-queue answer <id> <label or text>`;
  `Not now` records nothing, so the row stays open. The asking worker parks its item and moves on; the answer reaches
  it as the `[queue qN]` line.

## Colours (the mockup's tokens, drawn as raw colours)

| Token | Hex | Used for |
| --- | --- | --- |
| pane | `#1b1a18` | pane background |
| fg | `#e6e3da` | titles, Do text, field text |
| soft | `#c9c5bb` | Why you, Unblocks |
| dim | `#9a968c` | labels, `from · age`, "oldest first", the answered list |
| box | `#3a3935` | card border (not text) |
| accent | `#e08a63` | count badge background, primary button |
| accent-fg | `#f0a988` | item number, "You asked", the pane's `⚑` warnings |
| ok | `#8fc27e` | the ✓ of the empty state and of answered rows |
| badge text | `#161615` | the count on the accent badge |

Every text colour is measured at 4.5:1 or more on the pane background (see the live check in the DONE line).
`faint` (`#6f6c64`) from the mockup is 3.3:1 there, so it is not used for text.

## Type and layout

- The terminal has one monospaced face and one size; weight is bold or regular only.
- Pane body: column, 1 row between cards; head row, cards, a flexible gap, then "Answered today".
- Text wraps inside the card; titles longer than the row are cut with "…".

## Never use

- Emoji as icons. The only glyphs are `⚑` (waiting) and `✓` (done), both text characters.
- Colour as the only meaning: every state also has words or a glyph (count, `✓`, "Answered today").
- Red and green as a pair (the ok green never sits next to a red).
- Anything that blinks, spins or moves by itself; the count changes only when the queue does.
- The `faint` colour for text, and any text colour under 4.5:1 on the pane background.
- More than one primary button per card.
