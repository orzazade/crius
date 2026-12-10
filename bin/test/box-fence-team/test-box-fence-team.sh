#!/bin/bash
# Tests for bin/box-fence-team (the per-team Unix-user fence on a Linux team box; ARCHITECTURE §5 step 2).
# Fake sudo, getent, id, useradd, usermod, userdel, groupdel, chown, chmod, stat, install, visudo and pgrep on PATH
# keep users, owners and modes in a temp dir; CRIUS_FENCE_ROOT puts /srv, /etc and /usr/local under it.
# Run: bash test-box-fence-team.sh
set -u
here=$(cd "$(dirname "$0")" && pwd)
tool=${BOX_FENCE_TEAM:-$here/../../box-fence-team}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/test-box-fence-team.XXXXXX") || exit 1
trap 'case $tmp in */test-box-fence-team.??????) rm -rf -- "$tmp" ;; esac' EXIT
pass=0 fail=0
ok()  { pass=$((pass+1)); echo "PASS $1"; }
bad() { fail=$((fail+1)); echo "FAIL $1"; printf '     got: %s\n' "${2:-<empty>}"; }

R=$tmp/root DB=$tmp/db
mkdir -p "$tmp/bin"
# meta: owner:group and mode of a path, kept in $DB/meta/<path with / as %>; a path made by sudo mkdir is root:root 755
cat > "$tmp/bin/_meta" <<'EOF'
k() { printf '%s' "$1" | tr / %; }
get() { [ -e "$1" ] || [ -L "$1" ] || return 1; cat "$FAKE_DB/meta/$(k "$1")" 2>/dev/null || echo "root:root 755"; }
set_owner() { local m; m=$(get "$2") || return 1; echo "$1 ${m#* }" > "$FAKE_DB/meta/$(k "$2")"; }
set_mode() { local m; m=$(get "$2") || return 1; echo "${m%% *} $1" > "$FAKE_DB/meta/$(k "$2")"; }
strip0() { local m=$1; while [ ${#m} -gt 3 ] && [ "${m#0}" != "$m" ]; do m=${m#0}; done; echo "$m"; }
EOF
cat > "$tmp/bin/stat" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/_meta"
[ "$1 $2 $3" = "-c %U:%G %a --" ] || { echo "fake stat: $*" >&2; exit 9; }
get "$4" || { echo "stat: cannot stat '$4'" >&2; exit 1; }
EOF
cat > "$tmp/bin/chown" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/_meta"
[ "$1" = -- ] || exit 9; set_owner "$2" "$3"
EOF
cat > "$tmp/bin/chmod" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/_meta"
# GNU chmod keeps a directory's setgid bit unless the octal mode has 5 digits ("00750")
case "$1" in
--) new=$(strip0 "$2"); cur=$(get "$3") || exit 1; cur=${cur#* }
    if [ ${#2} -lt 5 ] && [ -d "$3" ] && [ ${#cur} = 4 ] && [ ${#new} = 3 ]; then new=${cur:0:1}$new; fi
    set_mode "$new" "$3" ;;
+x) exec /bin/chmod "$@" ;;
*) exit 9 ;;
esac
EOF
cat > "$tmp/bin/install" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/_meta"
[ "$1 $3 $5" = "-o -g -m" ] && [ "$7" = -- ] || { echo "fake install: $*" >&2; exit 9; }
cp -- "$8" "$9" || exit 1
echo "$2:$4 $(strip0 "$6")" > "$FAKE_DB/meta/$(k "$9")"
EOF
cat > "$tmp/bin/visudo" <<'EOF'
#!/bin/bash
good() { local l; while IFS= read -r l; do
  [ -z "$l" ] && continue
  [[ $l =~ ^crius\ ALL=\(t-[a-z][a-z0-9-]*\)\ NOPASSWD:\ /usr/local/bin/crius-t3$ ]] || { echo "syntax error: $l" >&2; return 1; }
done; }
[ -n "${FAKE_VISUDO_BAD:-}" ] && { echo "fake visudo: refused" >&2; exit 1; }
case "$*" in
"-cf -") good ;;
"-cf "*) good < "$2" ;;
-c) [ -n "${FAKE_VISUDO_ALL_BAD:-}" ] && exit 1; for f in "$CRIUS_FENCE_ROOT"/etc/sudoers.d/91-crius-*; do [ -e "$f" ] || continue; good < "$f" || exit 1; done ;;
*) echo "fake visudo: $*" >&2; exit 9 ;;
esac
EOF
cat > "$tmp/bin/getent" <<'EOF'
#!/bin/bash
f=$FAKE_DB/$1; [ -f "$f" ] || exit 9
l=$(/usr/bin/grep "^$2:" "$f") || exit 2
echo "$l"
EOF
cat > "$tmp/bin/id" <<'EOF'
#!/bin/bash
[ "$1" = -nG ] || exit 9
p=$(/usr/bin/grep "^$2:" "$FAKE_DB/passwd") || { echo "id: '$2': no such user" >&2; exit 1; }
gid=$(echo "$p" | cut -d: -f4)
out=$(awk -F: -v g="$gid" '$3 == g { print $1 }' "$FAKE_DB/group")
for g in $(awk -F: -v u="$2" '{ n = split($4, m, ","); for (i = 1; i <= n; i++) if (m[i] == u) print $1 }' "$FAKE_DB/group"); do
  [ "$g" = "$out" ] || out="$out $g"
done
echo "$out"
EOF
cat > "$tmp/bin/useradd" <<'EOF'
#!/bin/bash
. "$(dirname "$0")/_meta"
u=${!#}; want="--create-home --home-dir /home/$u --shell /bin/bash --user-group $u"
[ "$*" = "$want" ] || { echo "fake useradd: $*" >&2; exit 9; }
 id=$((2000 + $(wc -l < "$FAKE_DB/passwd")))
echo "$u:x:$id:" >> "$FAKE_DB/group"
echo "$u:x:$id:$id::/home/$u:/bin/bash" >> "$FAKE_DB/passwd"
echo "$u:!:20000:0:99999:7:::" >> "$FAKE_DB/shadow"
mkdir -p "$CRIUS_FENCE_ROOT/home/$u" && echo "$u:$u 750" > "$FAKE_DB/meta/$(k "$CRIUS_FENCE_ROOT/home/$u")"
EOF
cat > "$tmp/bin/usermod" <<'EOF'
#!/bin/bash
[ "$1" = -aG ] || exit 9
awk -F: -v OFS=: -v g="$2" -v u="$3" '$1 == g { $4 = ($4 == "" ? u : $4 "," u) } { print }' "$FAKE_DB/group" > "$FAKE_DB/g.new" && mv "$FAKE_DB/g.new" "$FAKE_DB/group"
EOF
cat > "$tmp/bin/userdel" <<'EOF'
#!/bin/bash
[ "$1" = --remove ] || exit 9; u=$2
/usr/bin/grep -q "^$u:" "$FAKE_DB/passwd" || exit 6
for f in passwd shadow; do /usr/bin/grep -v "^$u:" "$FAKE_DB/$f" > "$FAKE_DB/x.new"; mv "$FAKE_DB/x.new" "$FAKE_DB/$f"; done
# drop u from member lists; its own group goes too when nobody else is in it (USERGROUPS_ENAB yes)
awk -F: -v OFS=: -v u="$u" '{ n = split($4, m, ","); s = ""; for (i = 1; i <= n; i++) if (m[i] != u) s = (s == "" ? m[i] : s "," m[i]); $4 = s }
  !($1 == u && $4 == "") { print }' "$FAKE_DB/group" > "$FAKE_DB/g.new" && mv "$FAKE_DB/g.new" "$FAKE_DB/group"
rm -rf -- "$CRIUS_FENCE_ROOT/home/$u"
EOF
cat > "$tmp/bin/groupdel" <<'EOF'
#!/bin/bash
/usr/bin/grep -v "^$1:" "$FAKE_DB/group" > "$FAKE_DB/g.new" && mv "$FAKE_DB/g.new" "$FAKE_DB/group"
EOF
cat > "$tmp/bin/pgrep" <<'EOF'
#!/bin/bash
[ "$1" = -u ] || exit 9
case " ${FAKE_PROCS:-} " in *" $2 "*) echo 4242 ;; *) exit 1 ;; esac
EOF
# fake sudo: runs the command as is; for "sudo -n -u U -- /usr/bin/printenv HOME" prints U's home the way Ubuntu's
# env_reset sets it (FAKE_SUDO_KEEPS_HOME=1: the caller's HOME, as a sudo that keeps HOME would)
cat > "$tmp/bin/sudo" <<'EOF'
#!/bin/bash
if [ "$1 $2" = "-n -u" ] && [ "$4 $5 $6" = "-- /usr/bin/printenv HOME" ]; then
  [ -n "${FAKE_SUDO_KEEPS_HOME:-}" ] && { echo "$HOME"; exit 0; }
  /usr/bin/grep "^$3:" "$FAKE_DB/passwd" | cut -d: -f6; exit 0
fi
exec "$@"
EOF
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH" FAKE_DB="$DB" CRIUS_FENCE_ROOT="$R"

reset() {
  rm -rf "$R" "$DB"; mkdir -p "$R/etc/sudoers.d" "$R/usr/local/bin" "$R/srv" "$R/home/crius" "$DB/meta"
  printf 'root:x:0:0:root:/root:/bin/bash\ncrius:x:1000:1000:crius:/home/crius:/bin/bash\n' > "$DB/passwd"
  printf 'root:x:0:\nsudo:x:27:crius\ndocker:x:111:crius\ncrius:x:1000:\n' > "$DB/group"
  printf 'root:*:1::::::\ncrius:$6$hash:1::::::\n' > "$DB/shadow"
  echo 'crius ALL=(ALL) NOPASSWD:ALL' > "$R/etc/sudoers.d/90-crius"
}
m() { stat -c '%U:%G %a' -- "$1" 2>/dev/null || echo none; }
t3=$tmp/crius-t3; printf '#!/bin/sh\necho crius-t3\n' > "$t3"; /bin/chmod +x "$t3"
line='crius ALL=(t-crius-next) NOPASSWD: /usr/local/bin/crius-t3'

# 1: team names
reset
for n in crius-next a quotes2 a-b-c "$(printf 'a%.0s' $(seq 30))"; do
  out=$("$tool" check "$n" 2>&1); rc=$?
  [ $rc = 1 ] && [[ $out == *"MISSING user t-$n"* ]] && ok "name '$n' accepted" || bad "name '$n' rc=$rc" "$out"
done
for n in Quotes 1abc -x a_b a.b "a b" "../x" "$(printf 'a%.0s' $(seq 31))" "x;rm"; do
  out=$("$tool" check "$n" 2>&1); rc=$?
  [ $rc = 2 ] && [[ $out == *"bad team name"* ]] && ok "name '$n' refused" || bad "name '$n' rc=$rc" "$out"
done

# 2: usage
for a in "" "apply" "apply crius-next --force" "check crius-next --crius-t3 $t3" "undo crius-next --bogus" "zap crius-next" \
         "apply crius-next --crius-t3"; do
  out=$("$tool" $a 2>&1); rc=$?
  [ $rc = 2 ] && [[ $out == *usage* ]] && ok "usage for '$a'" || bad "usage '$a' rc=$rc" "$out"
done

# 3: apply refuses without a crius-t3 file and makes nothing
reset
out=$("$tool" apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"needs --crius-t3"* ]] && ! /usr/bin/grep -q t-crius-next "$DB/passwd" && ok "apply without --crius-t3 refused" || bad "no t3 rc=$rc" "$out"
out=$("$tool" apply crius-next --crius-t3 "$tmp/nope" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"not an executable file"* ]] && [ ! -e "$R/srv/crius" ] && ok "apply with a missing crius-t3 refused" || bad "missing t3 rc=$rc" "$out"

# 4: apply on a fresh box makes exactly the fence, then check passes
reset
out=$("$tool" check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING user t-crius-next"* ]] && [[ $out == *"MISSING $R/srv/crius/results/crius-next "* ]] && ok "check fails on a fresh box" || bad "fresh check rc=$rc" "$out"
out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"OK fence for team crius-next"* ]] && [[ $out != *MISSING* ]] && ok "apply then check passes" || bad "apply rc=$rc" "$out"
s=$R/srv/crius
got="$(m "$s") | $(m "$s/results") | $(m "$s/results/crius-next") | $(m "$s/results/crius-next/.started") | $(m "$s/logins/crius-next") | $(m "$s/worktrees/crius-next")"
want="root:crius 751 | root:crius 751 | t-crius-next:crius 2770 | t-crius-next:crius 2770 | t-crius-next:t-crius-next 700 | t-crius-next:t-crius-next 700"
[ "$got" = "$want" ] && ok "folders have the right owners and modes" || bad "folders" "$got"
[ "$(cat "$R/etc/sudoers.d/91-crius-crius-next")" = "$line" ] && [ "$(m "$R/etc/sudoers.d/91-crius-crius-next")" = "root:root 440" ] \
  && ok "sudoers file holds exactly the one line, root:root 440" || bad "sudoers" "$(cat "$R/etc/sudoers.d/91-crius-crius-next" 2>&1)"
cmp -s "$t3" "$R/usr/local/bin/crius-t3" && [ "$(m "$R/usr/local/bin/crius-t3")" = "root:root 755" ] && ok "crius-t3 installed root:root 755" || bad "crius-t3" "$(m "$R/usr/local/bin/crius-t3")"
[ "$(id -nG t-crius-next)" = "t-crius-next" ] && /usr/bin/grep -q '^t-crius-next:!:' "$DB/shadow" \
  && /usr/bin/grep -q '^t-crius-next:x:[0-9]*:[0-9]*::/home/t-crius-next:/bin/bash$' "$DB/passwd" \
  && ok "user: only its own group, no password, home and bash" || bad "user" "$(id -nG t-crius-next) $(/usr/bin/grep t-crius-next "$DB/passwd")"
[ "$(/usr/bin/grep '^crius:' "$DB/group")" = "crius:x:1000:" ] && /usr/bin/grep -q '^sudo:x:27:crius$' "$DB/group" \
  && /usr/bin/grep -q '^docker:x:111:crius$' "$DB/group" && ok "groups crius, sudo and docker untouched" || bad "groups" "$(cat "$DB/group")"

# 5: a second apply changes nothing
out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 0 ] && ! printf '%s\n' "$out" | /usr/bin/grep -qE '^(made|set|put|added) ' && ok "second apply changes nothing" || bad "second apply rc=$rc" "$out"

# 6: check finds a wrong mode, apply puts it back; a new crius-t3 build replaces the old one
chmod -- 2750 "$s/results/crius-next/.started"
out=$("$tool" check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $s/results/crius-next/.started t-crius-next:crius 2770 (have t-crius-next:crius 2750)"* ]] && ok "check finds a wrong mode" || bad "wrong mode rc=$rc" "$out"
printf '#!/bin/sh\necho v2\n' > "$tmp/crius-t3.v2"; /bin/chmod +x "$tmp/crius-t3.v2"
out=$("$tool" apply crius-next --crius-t3 "$tmp/crius-t3.v2" 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"set     $s/results/crius-next/.started t-crius-next:crius 2770"* ]] && cmp -s "$tmp/crius-t3.v2" "$R/usr/local/bin/crius-t3" \
  && ok "apply repairs the mode and puts the new crius-t3" || bad "repair rc=$rc" "$out"

# 6b: a setgid bit on a 700 folder is cleared (GNU chmod needs a 5-digit mode for that)
chmod -- 02700 "$s/logins/crius-next"
out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 0 ] && [ "$(m "$s/logins/crius-next")" = "t-crius-next:t-crius-next 700" ] && ok "apply clears a stray setgid bit" || bad "setgid rc=$rc $(m "$s/logins/crius-next")" "$out"

# 7: check fails when sudo would keep the caller's HOME (crius-t3 would then look for t3 in crius's home)
out=$(FAKE_SUDO_KEEPS_HOME=1 HOME=/home/crius "$tool" check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING sudo -u t-crius-next sets HOME=/home/t-crius-next (have /home/crius)"* ]] && ok "check catches a sudo that keeps HOME" || bad "home rc=$rc" "$out"

# 8: a second team; undo of the first keeps crius-t3, /srv/crius and the other team
"$tool" apply other --crius-t3 "$t3" >/dev/null 2>&1 || bad "apply other" ""
out=$("$tool" undo crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ ! -e "$R/etc/sudoers.d/91-crius-crius-next" ] && [ -e "$R/usr/local/bin/crius-t3" ] && [[ $out == *"kept    $R/usr/local/bin/crius-t3 (still used by: 91-crius-other"* ]] \
  && ok "undo of one team keeps crius-t3 for the other" || bad "undo one rc=$rc" "$out"
[ ! -e "$s/results/crius-next" ] && [ ! -e "$s/logins/crius-next" ] && [ ! -e "$s/worktrees/crius-next" ] && [ ! -e "$R/home/t-crius-next" ] \
  && ! /usr/bin/grep -q t-crius-next "$DB/passwd" "$DB/group" "$DB/shadow" && ok "undo removes the team's folders, user, group and home" || bad "undo leftovers" "$(ls -R "$s")"
out=$("$tool" check other 2>&1); rc=$?
[ $rc = 0 ] && [ -e "$R/etc/sudoers.d/90-crius" ] && [ "$(/usr/bin/grep '^crius:' "$DB/group")" = "crius:x:1000:" ] && ok "the other team, 90-crius and group crius are untouched" || bad "other rc=$rc" "$out"

# 9: undo refuses a non-empty worktrees/<team> (and removes nothing) until --force
mkdir -p "$s/worktrees/other/repo"
out=$("$tool" undo other 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"is not empty"* ]] && [ -e "$R/etc/sudoers.d/91-crius-other" ] && /usr/bin/grep -q '^t-other:' "$DB/passwd" && ok "undo refuses non-empty worktrees" || bad "wt rc=$rc" "$out"

# 10: undo refuses a team user with running processes
out=$(FAKE_PROCS=t-other "$tool" undo other --force 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"has running processes (4242"* ]] && [ -e "$R/etc/sudoers.d/91-crius-other" ] && [ -e "$s/worktrees/other/repo" ] && ok "undo refuses a team user with processes" || bad "procs rc=$rc" "$out"

# 11: undo --force of the last team leaves the box as before apply
out=$("$tool" undo other --force 2>&1); rc=$?
left=$(cd "$R" && find . -mindepth 1 | sort | tr '\n' ' ')
[ $rc = 0 ] && [ "$left" = "./etc ./etc/sudoers.d ./etc/sudoers.d/90-crius ./home ./home/crius ./srv ./usr ./usr/local ./usr/local/bin " ] \
  && ok "undo of the last team removes crius-t3 and /srv/crius" || bad "undo last rc=$rc left=[$left]" "$out"
[ "$(cat "$DB/passwd")" = "$(printf 'root:x:0:0:root:/root:/bin/bash\ncrius:x:1000:1000:crius:/home/crius:/bin/bash')" ] \
  && [ "$(cat "$DB/group")" = "$(printf 'root:x:0:\nsudo:x:27:crius\ndocker:x:111:crius\ncrius:x:1000:')" ] && ok "users and groups as before apply" || bad "db" "$(cat "$DB/passwd" "$DB/group")"
out=$("$tool" undo other 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"absent  user t-other"* ]] && ok "undo again is a no-op" || bad "undo again rc=$rc" "$out"

# 12: undo keeps a /srv/crius that holds something else
reset; "$tool" apply crius-next --crius-t3 "$t3" >/dev/null 2>&1; echo x > "$R/srv/crius/note"
out=$("$tool" undo crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ -e "$R/srv/crius/note" ] && [[ $out == *"kept    $R/srv/crius (not empty)"* ]] && ok "undo keeps a non-empty /srv/crius" || bad "srv rc=$rc" "$out"

# 13: an existing t-<team> of another shape is refused, never changed
for c in "docker:in docker" "crius:in crius" "password:has a password" "shell:shell is /bin/sh"; do
  reset
  echo "t-crius-next:x:1500:1500::/home/t-crius-next:/bin/bash" >> "$DB/passwd"; echo "t-crius-next:x:1500:" >> "$DB/group"
  echo "t-crius-next:!:1::::::" >> "$DB/shadow"
  case ${c%%:*} in
  docker) usermod -aG docker t-crius-next; want="groups are t-crius-next docker, want only t-crius-next" ;;
  crius) usermod -aG crius t-crius-next; want="groups are t-crius-next crius, want only t-crius-next" ;;
  password) sed -i.b 's/^t-crius-next:!:/t-crius-next:$6$x:/' "$DB/shadow"; want="has a password" ;;
  shell) sed -i.b 's#^\(t-crius-next:.*\):/bin/bash$#\1:/bin/sh#' "$DB/passwd"; want="shell is /bin/sh" ;;
  esac
  out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
  [ $rc = 1 ] && [[ $out == *"exists with another shape"*"$want"* ]] && [ ! -e "$R/srv/crius" ] && ok "existing user refused: ${c#*:}" || bad "shape ${c%%:*} rc=$rc" "$out"
done
# 13b: undo refuses a t-<team> of another shape unless --force (it may not be one apply made)
out=$("$tool" undo crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"is not the shape apply makes (shell is /bin/sh"* ]] && /usr/bin/grep -q '^t-crius-next:' "$DB/passwd" && ok "undo refuses a user of another shape" || bad "undo shape rc=$rc" "$out"
out=$("$tool" undo crius-next --force 2>&1); rc=$?
[ $rc = 0 ] && ! /usr/bin/grep -q '^t-crius-next:' "$DB/passwd" && ok "undo --force removes it" || bad "undo shape force rc=$rc" "$out"
# an existing user of the right shape is reused
reset
echo "t-crius-next:x:1500:1500::/home/t-crius-next:/bin/bash" >> "$DB/passwd"; echo "t-crius-next:x:1500:" >> "$DB/group"; echo "t-crius-next:!:1::::::" >> "$DB/shadow"
mkdir -p "$R/home/t-crius-next"; chown -- t-crius-next:t-crius-next "$R/home/t-crius-next"
out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"ok      user t-crius-next"* ]] && [[ $out != *"made    user"* ]] && ok "existing user of the right shape is reused" || bad "reuse rc=$rc" "$out"

# 13c: root never changes .started while the team user runs something (it could swap it for a symlink)
chmod -- 2750 "$R/srv/crius/results/crius-next/.started"
out=$(FAKE_PROCS=t-crius-next "$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *".started needs a change, but t-crius-next has running processes"* ]] && [ "$(m "$R/srv/crius/results/crius-next/.started")" = "t-crius-next:crius 2750" ] \
  && ok ".started is not changed while the team runs" || bad "started procs rc=$rc" "$out"
out=$(FAKE_PROCS=t-crius-next "$tool" check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $R/srv/crius/results/crius-next/.started"* ]] && ok "check still reports it" || bad "started procs check rc=$rc" "$out"

# 14: group crius missing -> apply refuses and never makes it
reset; /usr/bin/grep -v '^crius:' "$DB/group" > "$DB/g" && mv "$DB/g" "$DB/group"
out=$("$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"group crius is missing"* ]] && ! /usr/bin/grep -q '^crius:' "$DB/group" && ok "missing group crius refused" || bad "no crius rc=$rc" "$out"

# 15: visudo refuses the new file -> nothing installed; the whole config failing -> the new file is removed again
reset
out=$(FAKE_VISUDO_BAD=1 "$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"visudo refused"* ]] && [ ! -e "$R/etc/sudoers.d/91-crius-crius-next" ] && ok "visudo -cf failure installs nothing" || bad "visudo cf rc=$rc" "$out"
out=$(FAKE_VISUDO_ALL_BAD=1 "$tool" apply crius-next --crius-t3 "$t3" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"removed $R/etc/sudoers.d/91-crius-crius-next again"* ]] && [ ! -e "$R/etc/sudoers.d/91-crius-crius-next" ] \
  && [ -e "$R/etc/sudoers.d/90-crius" ] && ok "visudo -c failure removes the new file" || bad "visudo c rc=$rc" "$out"

# 16: the script itself parses, and passes shellcheck when it is installed
bash -n "$tool" && ok "bash -n" || bad "bash -n" ""
if command -v shellcheck >/dev/null; then
  out=$(shellcheck -S warning "$tool" 2>&1); rc=$?
  [ $rc = 0 ] && ok "shellcheck" || bad "shellcheck rc=$rc" "$out"
else echo "SKIP shellcheck (not installed)"; fi

echo "box-fence-team: $pass passed, $fail failed"
[ $fail = 0 ] && [ $pass -gt 0 ]
