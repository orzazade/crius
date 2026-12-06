// One row of the owner queue as `crius-queue list --json` prints it (cmd/crius-queue).
export type Item = {
  id: string
  title: string
  do?: string
  why?: string
  unblocks?: string
  detail?: string // what a GOAL ask points to (a file section, a label), read in when the row opened
  earlier?: string // the owner's answer to the same question more than a day before: context only
  options?: string[]
  from: string
  opened: string
  state: 'open' | 'answered'
  answer?: string
  answeredAt?: string
  asked?: string // the owner's last answer that asked back: the card stays open
  askedAt?: string
  age: string
}

// untold: repeats whose asker could not be told the earlier answer, with why
// unread: each lead whose GOAL block crius-queue could not read, as "<lead>: <why>"; held: each GOAL ask held back,
// as "<lead>: <why>" (the owner may have answered it already)
// repeats: questions refused as the owner answered them already (all time)
export type View = { open: Item[]; answered: Item[]; now: string; unread?: string[]; held?: string[]; repeats?: number; untold?: string[] }

declare module 'claude-code' {
  interface PluginState {
    'owner-queue': {
      view: Shaped<View | null>
      error: string | null
      busy: string | null
      outbox: string[]
    }
  }
}
