#!/bin/bash
# Tests for bin/box-never-sleep (stops a Linux team box from sleeping; PLAN Phase 2 item 1).
# Fake systemctl, busctl and sudo on PATH keep unit and logind state in a temp dir. Run: bash test-box-never-sleep.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
tool=${BOX_NEVER_SLEEP:-$here/../../box-never-sleep}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/test-box-never-sleep.XXXXXX") || exit 1
trap 'case $tmp in */test-box-never-sleep.??????) rm -rf -- "$tmp" ;; esac' EXIT
pass=0 fail=0
ok()  { pass=$((pass+1)); echo "PASS $1"; }
bad() { fail=$((fail+1)); echo "FAIL $1"; printf '     got: %s\n' "${2:-<empty>}"; }

mkdir -p "$tmp/bin" "$tmp/units"
# fake systemctl: a file units/U is a mask on disk, units/U.runtime a --runtime mask; FAKE_FAIL_SHOW / FAKE_FAIL_MASK
# make those calls fail (mask after masking its first unit); FAKE_PENDING lists units waiting for a daemon reload.
cat > "$tmp/bin/systemctl" <<'EOF'
#!/bin/bash
d=$FAKE_UNITS
case "$*" in
"show * -p Id -p NeedDaemonReload")
  [ -n "${FAKE_BADSHAPE:-}" ] && printf 'NeedDaemonReload=yes\n\n'
  for u in a.service ${FAKE_PENDING:-}; do echo "Id=$u"; case " ${FAKE_PENDING:-} " in *" $u "*) echo NeedDaemonReload=yes ;; *) echo NeedDaemonReload=no ;; esac; echo; done ;;
"show -p UnitFileState --value "*)
  [ -n "${FAKE_FAIL_SHOW:-}" ] && exit 1
  u=${!#}; if [ -e "$d/$u" ]; then echo masked; elif [ -e "$d/$u.runtime" ]; then echo masked-runtime; else echo static; fi ;;
"mask "*) shift; for u; do touch "$d/$u"; if [ -n "${FAKE_FAIL_MASK:-}" ]; then exit 1; fi; done ;;
"unmask "*) shift; for u; do rm -f "$d/$u"; done ;;
*) echo "fake systemctl: unexpected call: $*" >&2; exit 9 ;;
esac
EOF
cat > "$tmp/bin/busctl" <<'EOF'
#!/bin/bash
[ "$1 $2 $3 $4" = "get-property org.freedesktop.login1 /org/freedesktop/login1 org.freedesktop.login1.Manager" ] || { echo "fake busctl: $*" >&2; exit 9; }
case $5 in
HandleLidSwitch) v=${FAKE_LID-ignore} ;;
HandleLidSwitchExternalPower) v=${FAKE_LID_AC-ignore} ;;
HandleLidSwitchDocked) v=${FAKE_LID_DOCK-ignore} ;;
IdleAction) v=${FAKE_IDLE-ignore} ;;
*) exit 9 ;;
esac
[ "$v" = FAIL ] && exit 1
printf 's "%s"\n' "$v"
EOF
printf '#!/bin/bash\nexec "$@"\n' > "$tmp/bin/sudo"
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH" FAKE_UNITS="$tmp/units" CRIUS_NEVER_SLEEP_REC="$tmp/rec/never-sleep.masked"
all="sleep.target suspend.target hibernate.target hybrid-sleep.target suspend-then-hibernate.target"
reset() { rm -rf "$tmp/units" "$tmp/rec"; mkdir -p "$tmp/units"; }

# 1: check on a fresh box fails and names what is missing
out=$("$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL suspend.target UnitFileState=static"* ]] && ok "check fails on a box that can sleep" || bad "check fresh rc=$rc" "$out"

# 2: apply masks only the units not masked before, records them, then check passes
touch "$tmp/units/hibernate.target"   # the owner masked this one by hand earlier
out=$("$tool" apply 2>&1); rc=$?
rec=$(tr '\n' ' ' < "$CRIUS_NEVER_SLEEP_REC" 2>/dev/null)
[ $rc = 0 ] && [[ $out == *"OK never-sleep"* ]] && ok "apply then check passes" || bad "apply rc=$rc" "$out"
[[ " $rec" != *" hibernate.target "* ]] && [[ $rec == *suspend.target* ]] && ok "record holds only units this run masked" || bad "record" "$rec"

# 3: a second apply refuses (would overwrite the record and lose the undo)
out=$("$tool" apply 2>&1); rc=$?
[ $rc = 2 ] && [[ $out == *"already applied"* ]] && ok "second apply refused" || bad "second apply rc=$rc" "$out"

# 4: undo unmasks exactly what apply masked; the hand-masked unit stays
out=$("$tool" undo 2>&1); rc=$?
left=$(ls "$tmp/units" | tr '\n' ' ')
[ $rc = 0 ] && [ "$left" = "hibernate.target " ] && ok "undo restores the state before apply" || bad "undo rc=$rc left=[$left]" "$out"
[ ! -e "$CRIUS_NEVER_SLEEP_REC" ] && ok "undo removes the record" || bad "record still there" ""
out=$("$tool" undo 2>&1); rc=$?
[ $rc = 2 ] && ok "undo with no record refused" || bad "second undo rc=$rc" "$out"

# 5: logind is read live; each lid or idle setting that would sleep or power off fails check
reset; for u in $all; do touch "$tmp/units/$u"; done
for c in "FAKE_LID=suspend:HandleLidSwitch=suspend" "FAKE_LID_AC=poweroff:HandleLidSwitchExternalPower=poweroff" \
         "FAKE_IDLE=suspend:IdleAction=suspend" "FAKE_LID=FAIL:HandleLidSwitch: logind not read" \
         "FAKE_LID_DOCK=poweroff:HandleLidSwitchDocked=poweroff"; do
  set_=${c%%:*} want=${c#*:}
  out=$(env "$set_" "$tool" check 2>&1); rc=$?
  [ $rc = 1 ] && [[ $out == *"FAIL $want"* ]] && ok "check fails on $want" || bad "logind $set_ rc=$rc" "$out"
done
out=$(FAKE_IDLE=lock "$tool" check 2>&1); rc=$?
[ $rc = 0 ] && ok "IdleAction=lock is fine" || bad "idle lock rc=$rc" "$out"
# an unset ExternalPower (busctl: s "") means "as on battery"
out=$(FAKE_LID_AC="" "$tool" check 2>&1); rc=$?
[ $rc = 0 ] && ok "empty ExternalPower follows an ignored lid" || bad "empty AC rc=$rc" "$out"
out=$(FAKE_LID_AC="" FAKE_LID=suspend "$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL HandleLidSwitchExternalPower=suspend"* ]] && ok "empty ExternalPower follows a suspending lid" || bad "empty AC lid suspend rc=$rc" "$out"

# 6: a --runtime mask is gone after a reboot: apply masks it on disk, check does not count it
reset; for u in $all; do touch "$tmp/units/$u"; done; rm "$tmp/units/sleep.target"; touch "$tmp/units/sleep.target.runtime"
out=$("$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL sleep.target UnitFileState=masked-runtime"* ]] && ok "runtime mask is not counted" || bad "runtime rc=$rc" "$out"
out=$("$tool" apply 2>&1); rc=$?
[ $rc = 0 ] && [ "$(cat "$CRIUS_NEVER_SLEEP_REC")" = sleep.target ] && ok "apply masks the runtime-only unit on disk" || bad "apply runtime rc=$rc" "$out"

# 7: all masked already: apply records nothing and undo unmasks nothing
reset; for u in $all; do touch "$tmp/units/$u"; done
out=$("$tool" apply 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"none (all were masked already)"* ]] && ok "all masked already: apply masks nothing" || bad "apply all-masked rc=$rc" "$out"
out=$("$tool" undo 2>&1); rc=$?
[ $rc = 0 ] && [ "$(ls "$tmp/units" | wc -l | tr -d ' ')" = 5 ] && ok "all masked already: apply and undo change nothing" || bad "undo all-masked rc=$rc" "$out"

# 8: a unit waiting for a daemon reload refuses apply and changes nothing
reset
out=$(FAKE_PENDING="quotes-api.service" "$tool" apply 2>&1); rc=$?
[ $rc = 3 ] && [[ $out == *"quotes-api.service"* ]] && [ ! -e "$CRIUS_NEVER_SLEEP_REC" ] && [ -z "$(ls "$tmp/units")" ] \
  && ok "pending daemon reload refuses apply" || bad "pending rc=$rc" "$out"
"$tool" apply >/dev/null 2>&1
out=$(FAKE_PENDING="quotes-api.service" "$tool" undo 2>&1); rc=$?
[ $rc = 3 ] && [ -e "$CRIUS_NEVER_SLEEP_REC" ] && [ "$(ls "$tmp/units" | wc -l | tr -d ' ')" = 5 ] \
  && ok "pending daemon reload refuses undo" || bad "pending undo rc=$rc" "$out"

# 8b: show output in another shape (a yes line with no Id before it) refuses, never reads as "none pending"
reset
out=$(FAKE_BADSHAPE=1 "$tool" apply 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"changed shape"* ]] && [ -z "$(ls "$tmp/units")" ] && ok "unparsed pending unit refuses apply" || bad "bad shape rc=$rc" "$out"

# 9: mask fails part way: apply fails, and undo still puts back the state before
reset
out=$(FAKE_FAIL_MASK=1 "$tool" apply 2>&1); rc=$?
[ $rc = 1 ] || bad "failed mask rc=$rc" "$out"
out=$("$tool" undo 2>&1); rc=$?
[ $rc = 0 ] && [ -z "$(ls "$tmp/units")" ] && ok "failed apply can be undone" || bad "undo after failed mask rc=$rc left=$(ls "$tmp/units")" "$out"

# 10: systemctl show failing is a failure, never OK
reset; for u in $all; do touch "$tmp/units/$u"; done
out=$(FAKE_FAIL_SHOW=1 "$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"systemctl show failed"* ]] && ok "show failing fails check" || bad "show fail rc=$rc" "$out"

# 11: no argument -> usage, rc 2
out=$("$tool" 2>&1); rc=$?
[ $rc = 2 ] && [[ $out == *usage* ]] && ok "usage" || bad "usage rc=$rc" "$out"

echo "box-never-sleep: $pass passed, $fail failed"
[ $fail = 0 ] && [ $pass -gt 0 ]
