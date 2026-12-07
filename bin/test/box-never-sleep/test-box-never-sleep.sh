#!/bin/bash
# Tests for bin/box-never-sleep (stops a Linux team box from sleeping; PLAN Phase 2 item 1).
# Fake systemctl, systemd-analyze and sudo on PATH keep unit state in a temp dir. Run: bash test-box-never-sleep.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
tool=${BOX_NEVER_SLEEP:-$here/../../box-never-sleep}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/test-box-never-sleep.XXXXXX") || exit 1
trap 'case $tmp in */test-box-never-sleep.??????) rm -rf -- "$tmp" ;; esac' EXIT
pass=0 fail=0
ok()  { pass=$((pass+1)); echo "PASS $1"; }
bad() { fail=$((fail+1)); echo "FAIL $1"; printf '     got: %s\n' "${2:-<empty>}"; }

mkdir -p "$tmp/bin" "$tmp/units"
cat > "$tmp/bin/systemctl" <<'EOF'
#!/bin/bash
# fake: "show -p LoadState --value U", "mask U...", "unmask U..."; state = file per masked unit
d=$FAKE_UNITS
case $1 in
show) u=${!#}; [ -e "$d/$u" ] && echo masked || echo loaded ;;
mask) shift; for u; do touch "$d/$u"; echo "$u" >> "$d/.calls-mask"; done ;;
unmask) shift; for u; do rm -f "$d/$u"; echo "$u" >> "$d/.calls-unmask"; done ;;
*) echo "fake systemctl: $*" >&2; exit 9 ;;
esac
EOF
cat > "$tmp/bin/systemd-analyze" <<'EOF'
#!/bin/bash
printf '[Login]\n#HandleLidSwitch=suspend\n%s\n' "${FAKE_LID-HandleLidSwitch=ignore}"
EOF
printf '#!/bin/bash\nexec "$@"\n' > "$tmp/bin/sudo"
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH" FAKE_UNITS="$tmp/units" CRIUS_NEVER_SLEEP_REC="$tmp/rec/never-sleep.masked"
all="sleep.target suspend.target hibernate.target hybrid-sleep.target suspend-then-hibernate.target"

# 1: check on a fresh box fails and names what is missing
out=$("$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL suspend.target"* ]] && ok "check fails on a box that can sleep" || bad "check fresh rc=$rc" "$out"

# 2: apply masks only the units not masked before, records them, then check passes
touch "$tmp/units/hibernate.target"   # the owner masked this one by hand earlier
out=$("$tool" apply 2>&1); rc=$?
rec=$(tr '\n' ' ' < "$CRIUS_NEVER_SLEEP_REC" 2>/dev/null)
[ $rc = 0 ] && [[ $out == *"OK never-sleep"* ]] && ok "apply then check passes" || bad "apply rc=$rc" "$out"
[[ " $rec" != *" hibernate.target "* ]] && [[ $rec == *suspend.target* ]] && ok "record holds only units this run masked" || bad "record" "$rec"
"$tool" check >/dev/null 2>&1 && ok "check passes after apply" || bad "check after apply" "$("$tool" check 2>&1)"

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

# 5: check fails when the lid still suspends, even with every target masked
for u in $all; do touch "$tmp/units/$u"; done
out=$(FAKE_LID="HandleLidSwitch=suspend" "$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL HandleLidSwitch=suspend"* ]] && ok "check fails when the lid suspends" || bad "lid rc=$rc" "$out"
out=$(FAKE_LID="" "$tool" check 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"FAIL HandleLidSwitch=default"* ]] && ok "check fails when the lid setting is default" || bad "lid default rc=$rc" "$out"

# 6: no argument -> usage, rc 2
out=$("$tool" 2>&1); rc=$?
[ $rc = 2 ] && [[ $out == *usage* ]] && ok "usage" || bad "usage rc=$rc" "$out"

echo "box-never-sleep: $pass passed, $fail failed"
[ $fail = 0 ] && [ $pass -gt 0 ]
