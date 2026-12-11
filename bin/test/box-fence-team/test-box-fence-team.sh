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
+x|-R) exec /bin/chmod "$@" ;;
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
# "sudo -u U -- cmd" runs cmd with FAKE_AS=U, then records every new path under U's home as owned by U with its real mode
cat > "$tmp/bin/sudo" <<'EOF'
#!/bin/bash
if [ "$1 $2" = "-n -u" ] && [ "$4 $5 $6" = "-- /usr/bin/printenv HOME" ]; then
  [ -n "${FAKE_SUDO_KEEPS_HOME:-}" ] && { echo "$HOME"; exit 0; }
  /usr/bin/grep "^$3:" "$FAKE_DB/passwd" | cut -d: -f6; exit 0
fi
if [ "$1" = -u ] && [ "$3" = -- ]; then
  U=$2; shift 3
  echo "$U $*" >> "$FAKE_DB/as"
  FAKE_AS=$U "$@"; rc=$?
  . "$(dirname "$0")/_meta"
  h=$CRIUS_FENCE_ROOT/home/$U
  if [ -d "$h" ]; then find "$h" | while IFS= read -r p; do f=$FAKE_DB/meta/$(k "$p")
    [ -e "$f" ] || echo "$U:$U $(/usr/bin/stat -c %a "$p" 2>/dev/null || /usr/bin/stat -f %Lp "$p")" > "$f"; done; fi
  exit $rc
fi
exec "$@"
EOF
# systemctl --user: as crius only "cat t3code.service" (prints $FAKE_DB/crius-unit); as a team user it keeps the unit's
# state in $FAKE_DB/units/<user> and, on start, adds "<port> <uid>" to $FAKE_DB/listen (unless FAKE_T3_NO_LISTEN)
cat > "$tmp/bin/systemctl" <<'EOF'
#!/bin/bash
as=${FAKE_AS:-crius}
echo "$as $*" >> "$FAKE_DB/calls"
[ "$1" = --user ] || exit 9; shift
if [ "$as" = crius ]; then
  [ "$*" = "cat t3code.service" ] && [ -f "$FAKE_DB/crius-unit" ] || exit 1
  echo "# /home/crius/.config/systemd/user/t3code.service"; cat "$FAKE_DB/crius-unit"; exit 0
fi
[ -e "$CRIUS_FENCE_ROOT/var/lib/systemd/linger/$as" ] || { echo "Failed to connect to bus" >&2; exit 1; }
st=$FAKE_DB/units/$as; mkdir -p "$st"
uf=$CRIUS_FENCE_ROOT/home/$as/.config/systemd/user/t3code.service
uid=$(/usr/bin/grep "^$as:" "$FAKE_DB/passwd" | cut -d: -f3)
unlisten() { touch "$FAKE_DB/listen"; awk -v u="$uid" '$2 != u' "$FAKE_DB/listen" > "$FAKE_DB/l.new"; mv "$FAKE_DB/l.new" "$FAKE_DB/listen"; }
case "$1" in
show-environment|daemon-reload|reset-failed) ;;
is-enabled) [ -e "$st/enabled" ] && { echo enabled; exit 0; }; echo disabled; exit 1 ;;
is-active) [ -e "$st/active" ] && { echo active; exit 0; }; echo inactive; exit 3 ;;
enable) [ -f "$uf" ] || exit 1; touch "$st/enabled"; mkdir -p "${uf%/*}/default.target.wants" ;;
disable) rm -f "$st/enabled"; rmdir "${uf%/*}/default.target.wants" 2>/dev/null; true ;;
restart) [ -f "$uf" ] || exit 1; unlisten; touch "$st/active"
  [ -n "${FAKE_T3_NO_LISTEN:-}" ] || echo "$(sed -n 's/^Environment=T3CODE_PORT=//p' "$uf") $uid" >> "$FAKE_DB/listen" ;;
stop) rm -f "$st/active"; unlisten ;;
*) echo "fake systemctl: $*" >&2; exit 9 ;;
esac
EOF
cat > "$tmp/bin/loginctl" <<'EOF'
#!/bin/bash
d=$CRIUS_FENCE_ROOT/var/lib/systemd/linger
case $1 in enable-linger) mkdir -p "$d" && touch "$d/$2" ;; disable-linger) rm -f "$d/$2" ;; *) exit 9 ;; esac
EOF
# ss -ltnHe "sport = :P": a line per "P uid" in $FAKE_DB/listen (uid 0 prints no uid:, as the real ss)
cat > "$tmp/bin/ss" <<'EOF'
#!/bin/bash
[ "$1" = -ltnHe ] || exit 9
p=${2#sport = :}
[ -f "$FAKE_DB/listen" ] || exit 0
awk -v p="$p" '$1 == p { printf "LISTEN 0 511 127.0.0.1:%s 0.0.0.0:*%s ino:1\n", p, ($2 == 0 ? "" : " uid:" $2) }' "$FAKE_DB/listen"
EOF
chmod +x "$tmp/bin/"*
export PATH="$tmp/bin:$PATH" FAKE_DB="$DB" CRIUS_FENCE_ROOT="$R" CRIUS_T3_WAIT=1
CRIUS_FENCE_ROOT_USER=$(whoami); export CRIUS_FENCE_ROOT_USER

reset() {
  rm -rf "$R" "$DB"; mkdir -p "$R/etc/sudoers.d" "$R/usr/local/bin" "$R/usr/local/lib" "$R/srv" "$R/home/crius" "$DB/meta"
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
[ $rc = 0 ] && [ "$left" = "./etc ./etc/sudoers.d ./etc/sudoers.d/90-crius ./home ./home/crius ./srv ./usr ./usr/local ./usr/local/bin ./usr/local/lib " ] \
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

# ---- t3: the team user's own T3 server ----
# t3reset: a box with the fence for crius-next and other, and crius's T3 as on Legion (unit, runtime, settings, node)
CH=$R/home/crius
t3reset() {
  reset
  "$tool" apply crius-next --crius-t3 "$t3" >/dev/null 2>&1 && "$tool" apply other --crius-t3 "$t3" >/dev/null 2>&1 || bad "t3reset: fence apply" ""
  local rv=$CH/t3/home/runtime/versions/0.1.15 nv=$CH/.nvm/versions/node/v24.21.0
  mkdir -p "$rv/client" "$CH/t3/home/userdata/logs" "$CH/t3/caches" "$nv/bin" "$nv/lib/node_modules/@anthropic-ai/claude-code"
  printf '#!/bin/sh\necho t3 0.1.15\n' > "$rv/t3"; echo 0.1.15 > "$rv/.install-complete"; echo js > "$rv/client/app.js"
  /bin/chmod 755 "$rv/t3"
  echo 'CRIUS_PAIRING=secret' > "$CH/t3/home/service.env"; echo crius-state > "$CH/t3/home/userdata/state.db"
  printf '{"providerInstances":{"claudeAgent":{"driver":"claudeAgent","config":{"homePath":"~/.claude-work-max1","binaryPath":"/home/crius/.nvm/versions/node/v24.21.0/bin/claude"}}},"x":1}\n' > "$CH/t3/home/userdata/settings.json"
  printf '#!/bin/sh\nexec /bin/sh "$@"\n' > "$nv/bin/node"; /bin/chmod 775 "$nv/bin/node"
  printf '#!/usr/bin/env node\necho "2.1.0 (Claude Code)"\n' > "$nv/lib/node_modules/@anthropic-ai/claude-code/cli.js"
  /bin/chmod 775 "$nv/lib/node_modules/@anthropic-ai/claude-code/cli.js"
  ln -s ../lib/node_modules/@anthropic-ai/claude-code/cli.js "$nv/bin/claude"
  printf '%s\n' '[Unit]' 'Description=T3 Code' '[Service]' 'EnvironmentFile=/home/crius/t3/home/service.env' \
    'Environment=T3CODE_HOME=/home/crius/t3/home' 'Environment=T3CODE_PORT=3773' 'ExecStart=%h/t3/home/runtime/versions/0.1.15/t3 serve' \
    'KillMode=mixed' 'Restart=always' 'OOMScoreAdjust=-500' 'OOMPolicy=continue' 'MemoryMax=8G; rm -rf /' > "$DB/crius-unit"
  rm -f "$DB/calls" "$DB/as" "$DB/listen"
}
crius_sum() { (cd "$CH" && find . -type f -o -type l | sort | while IFS= read -r f; do echo "$f $(cksum < "$f")"; done; cksum < "$DB/crius-unit") | cksum; }
T=$R/home/t-crius-next; TH=$T/t3/home; U=$T/.config/systemd/user/t3code.service; ND=$R/usr/local/lib/crius/node-v24.21.0

# 17: usage of the t3 subcommand
for a in "t3" "t3 apply" "t3 zap crius-next" "t3 apply crius-next --force" "t3 undo crius-next --port 3774" "apply crius-next --port 3774" \
         "t3 apply crius-next --port"; do
  out=$("$tool" $a 2>&1); rc=$?
  [ $rc = 2 ] && [[ $out == *usage* ]] && ok "usage for '$a'" || bad "usage '$a' rc=$rc" "$out"
done

# 18: t3 check fails on a box with only the fence, and names what is missing
t3reset; before=$(crius_sum)
out=$("$tool" t3 check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $T/t3 "* ]] && [[ $out == *"MISSING unit t3code of t-crius-next active"* ]] && [[ $out == *"MISSING port 3774 listening as t-crius-next"* ]] \
  && [[ $out == *"MISSING linger for t-crius-next"* ]] && [[ $out != *"OK t3 for team"* ]] && ok "t3 check fails before t3 apply" || bad "t3 check fresh rc=$rc" "$out"

# 19: t3 apply refuses a port another uid listens on, and crius's port, and makes nothing
echo "3774 1000" > "$DB/listen"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"refused: port 3774 is in use by uid 1000"* ]] && [ ! -e "$T/t3" ] && [ ! -e "$R/var/lib/systemd/linger/t-crius-next" ] \
  && ok "t3 apply refuses a port in use" || bad "port in use rc=$rc" "$out"
echo "3774 0" > "$DB/listen"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"refused: port 3774 is in use by uid 0"* ]] && [ ! -e "$T/t3" ] && ok "t3 apply refuses a port root listens on" || bad "port root rc=$rc" "$out"
rm -f "$DB/listen"
out=$("$tool" t3 apply crius-next --port 3773 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"port 3773 is the crius user's t3code port"* ]] && [ ! -e "$T/t3" ] && ok "t3 apply refuses crius's port" || bad "port 3773 rc=$rc" "$out"
for p in 80 99999 abc; do
  out=$("$tool" t3 apply crius-next --port "$p" 2>&1); rc=$?
  [ $rc = 1 ] && [[ $out == *"bad --port"* ]] && ok "t3 apply refuses port '$p'" || bad "port $p rc=$rc" "$out"
done
out=$("$tool" t3 apply crius-next --host '127.0.0.1;x' 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"bad --host"* ]] && ok "t3 apply refuses a bad host" || bad "host rc=$rc" "$out"

# 20: t3 apply makes the server; check passes
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"OK t3 for team crius-next"* ]] && [[ $out != *MISSING* ]] && ok "t3 apply then t3 check passes" || bad "t3 apply rc=$rc" "$out"
want_unit="ExecStart=/home/t-crius-next/t3/home/runtime/versions/0.1.15/t3 serve"
for l in "$want_unit" "Environment=T3CODE_HOME=/home/t-crius-next/t3/home" "Environment=T3CODE_PORT=3774" "Environment=T3CODE_HOST=127.0.0.1" \
         "Environment=T3CODE_NO_BROWSER=1" "Environment=CLAUDE_CONFIG_DIR=/srv/crius/logins/crius-next" \
         "Environment=PATH=/usr/local/lib/crius/node-v24.21.0/bin:/usr/local/bin:/usr/bin:/bin" "KillMode=mixed" "Restart=always" \
         "OOMScoreAdjust=-500" "OOMPolicy=continue" "StandardOutput=append:/home/t-crius-next/t3/home/userdata/logs/t3code.log" "WantedBy=default.target"; do
  /usr/bin/grep -qxF -- "$l" "$U" || { bad "unit line missing: $l" "$(cat "$U")"; continue; }
done
! /usr/bin/grep -qE 'EnvironmentFile|/home/crius|MemoryMax|rm -rf' "$U" && ok "unit has no EnvironmentFile, no crius path, no unsafe copied line" || bad "unit leaks" "$(cat "$U")"
[ "$(m "$T/t3")" = "t-crius-next:t-crius-next 700" ] && [ "$(m "$TH")" = "t-crius-next:t-crius-next 700" ] && [ "$(m "$U")" = "t-crius-next:t-crius-next 644" ] \
  && cmp -s "$CH/t3/home/runtime/versions/0.1.15/t3" "$TH/runtime/versions/0.1.15/t3" && [ -f "$TH/runtime/versions/0.1.15/client/app.js" ] \
  && ok "runtime copied, owned by the team user, 700" || bad "runtime" "$(m "$T/t3") $(m "$TH") $(m "$U")"
[ ! -e "$TH/service.env" ] && [ ! -e "$TH/userdata/state.db" ] && [ ! -e "$T/t3/caches" ] && [ -z "$(ls -A "$TH/runtime/versions" | /usr/bin/grep -v '^0.1.15$')" ] \
  && ok "no crius userdata, caches, service.env or staging left" || bad "copied too much" "$(cd "$T/t3" && find . | sort | tr '\n' ' ')"
[ "$(jq -c .providerInstances "$TH/userdata/settings.json")" = '{"claudeAgent":{"driver":"claudeAgent","displayName":"crius-next","config":{"binaryPath":"/usr/local/lib/crius/node-v24.21.0/bin/claude","homePath":"/srv/crius/logins/crius-next"}}}' ] \
  && ok "team settings name the shared claude and the team login dir" || bad "settings" "$(cat "$TH/userdata/settings.json")"
[ -z "$(find "$ND" ! -type l -perm -g+w)" ] && [ -z "$(find "$ND" ! -type l -perm -o+w)" ] && [ -L "$ND/bin/claude" ] && [ "$(PATH=$ND/bin:/usr/bin:/bin "$ND/bin/claude" --version)" = "2.1.0 (Claude Code)" ] \
  && ok "node copied read-only, claude runs" || bad "node" "$(ls -lR "$ND" | head -20)"
[ -e "$R/var/lib/systemd/linger/t-crius-next" ] && /usr/bin/grep -qx "t-crius-next --user restart t3code.service" "$DB/calls" && ok "linger on, unit started as the team user" || bad "linger/start" "$(cat "$DB/calls")"

# 21: never touches crius's unit, runtime, settings or node folder
[ "$(crius_sum)" = "$before" ] && [ -z "$(/usr/bin/grep -v '^crius --user cat t3code.service$' "$DB/calls" | /usr/bin/grep '^crius ')" ] \
  && ! /usr/bin/grep -q '^crius ' "$DB/as" && ok "crius's t3code and files untouched (only cat)" || bad "crius touched" "$(/usr/bin/grep '^crius' "$DB/calls" "$DB/as")"

# 22: a second t3 apply changes nothing and restarts nothing
n=$(/usr/bin/grep -c restart "$DB/calls")
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && ! printf '%s\n' "$out" | /usr/bin/grep -qE '^(made|set|put|started) ' && [ "$(/usr/bin/grep -c restart "$DB/calls")" = "$n" ] \
  && ok "second t3 apply changes nothing" || bad "second t3 apply rc=$rc" "$out"

# 23: check fails until every item is there: a stopped unit, a missing settings entry, a port not listening
FAKE_AS=t-crius-next systemctl --user stop t3code.service
out=$("$tool" t3 check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING unit t3code of t-crius-next active"* ]] && [[ $out == *"MISSING port 3774 listening"* ]] && ok "t3 check fails on a stopped unit" || bad "stopped rc=$rc" "$out"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"started t3code of t-crius-next"* ]] && ok "t3 apply starts a stopped unit" || bad "restart rc=$rc" "$out"
echo '{"providerInstances":{}}' > "$TH/userdata/settings.json"
out=$("$tool" t3 check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $TH/userdata/settings.json"* ]] && ok "t3 check finds a missing settings entry" || bad "settings rc=$rc" "$out"
"$tool" t3 apply crius-next >/dev/null 2>&1
FAKE_AS=t-crius-next systemctl --user stop t3code.service
out=$(FAKE_T3_NO_LISTEN=1 "$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING port 3774 listening as t-crius-next"* ]] && [[ $out == *"OK      unit t3code of t-crius-next active"* ]] \
  && ok "t3 apply fails when the server never listens" || bad "no listen rc=$rc" "$out"
"$tool" t3 apply crius-next >/dev/null 2>&1

# 24: a new port and host rewrite the unit and restart it; check with the old port then fails
out=$("$tool" t3 apply crius-next --port 3775 --host 100.64.0.5 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"put     $U"* ]] && /usr/bin/grep -qx 'Environment=T3CODE_HOST=100.64.0.5' "$U" && ok "t3 apply moves to a new port and host" || bad "new port rc=$rc" "$out"
out=$("$tool" t3 check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $U as apply writes it (port 3774"* ]] && ok "t3 check with other values fails" || bad "check old port rc=$rc" "$out"
"$tool" t3 apply crius-next >/dev/null 2>&1

# 25: a node folder with an absolute symlink is refused (it would point back into crius's home)
"$tool" t3 apply other --port 3776 >/dev/null 2>&1 || bad "apply other t3" ""
mkdir -p "$tmp/nodes/v24.22.0/bin"; cp "$CH/.nvm/versions/node/v24.21.0/bin/node" "$tmp/nodes/v24.22.0/bin/"
ln -s "$CH/.nvm/versions/node/v24.21.0/bin/claude" "$tmp/nodes/v24.22.0/bin/claude"
out=$("$tool" t3 apply other --port 3776 --node-dir "$tmp/nodes/v24.22.0" 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"absolute symlinks"* ]] && [ ! -e "$R/usr/local/lib/crius/node-v24.22.0" ] && ok "absolute symlink in the node folder refused" || bad "abs link rc=$rc" "$out"

# 26: undo refuses a wrong-shape t3 path (another home, or t3 a symlink) and stops nothing
cp "$DB/passwd" "$DB/passwd.keep"
sed -i.b 's#^\(t-crius-next:x:[0-9]*:[0-9]*::\)/home/t-crius-next:#\1/home/crius:#' "$DB/passwd"
out=$("$tool" t3 undo crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"refused: the home of t-crius-next is /home/crius"* ]] && [ -d "$CH/t3" ] && [ -e "$DB/units/t-crius-next/active" ] \
  && ok "t3 undo refuses another home" || bad "undo home rc=$rc" "$out"
mv "$DB/passwd.keep" "$DB/passwd"
mv "$T/t3" "$T/t3.real"; ln -s "$CH/t3" "$T/t3"
out=$("$tool" t3 undo crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"refused: $T/t3 is a symlink"* ]] && [ -f "$CH/t3/home/service.env" ] && [ -e "$DB/units/t-crius-next/active" ] \
  && ok "t3 undo refuses a symlinked t3 folder" || bad "undo link rc=$rc" "$out"
rm "$T/t3"; mv "$T/t3.real" "$T/t3"

# 27: undo of one team keeps the shared node folder for the other; undo of the last removes it; the fence stays
out=$("$tool" t3 undo crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ ! -e "$T/t3" ] && [ ! -e "$U" ] && [ ! -e "$T/.config" ] && [ ! -e "$R/var/lib/systemd/linger/t-crius-next" ] && [ ! -e "$DB/units/t-crius-next/active" ] \
  && [ -d "$ND" ] && [[ $out == *"kept    $ND (still used by: t-other)"* ]] && ok "t3 undo removes one team's server, keeps the shared node" || bad "t3 undo one rc=$rc" "$out"
out=$("$tool" check crius-next 2>&1); rc=$?
[ $rc = 0 ] && ok "the fence is untouched by t3 undo" || bad "fence after t3 undo rc=$rc" "$out"
out=$("$tool" t3 check other --port 3776 2>&1); rc=$?
[ $rc = 0 ] && ok "the other team's server still passes" || bad "other t3 rc=$rc" "$out"
out=$("$tool" t3 undo other 2>&1); rc=$?
[ $rc = 0 ] && [ ! -e "$ND" ] && [ ! -e "$R/usr/local/lib/crius" ] && ok "t3 undo of the last team removes the node folder" || bad "t3 undo last rc=$rc" "$out"
out=$("$tool" t3 undo other 2>&1); rc=$?
[ $rc = 0 ] && [[ $out == *"absent  $R/home/t-other/t3"* ]] && ok "t3 undo again is a no-op" || bad "t3 undo again rc=$rc" "$out"
[ "$(crius_sum)" = "$before" ] && ok "crius's files the same after all t3 runs" || bad "crius changed" ""

# 28: a team settings.json swapped for a symlink to another login's file is refused, and nothing of it is copied
t3reset; mkdir -p "$CH/.claude"; echo '{"providerInstances":{},"token":"s3cret"}' > "$CH/.claude/.credentials.json"
"$tool" t3 apply crius-next >/dev/null 2>&1 || bad "t3 apply for 28" ""
rm -f "$TH/userdata/settings.json"; ln -s "$CH/.claude/.credentials.json" "$TH/userdata/settings.json"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"settings.json is a symlink; not following it"* ]] && ! /usr/bin/grep -rqs s3cret "$T/t3" && [ -L "$TH/userdata/settings.json" ] \
  && ok "a symlinked team settings.json is refused, no secret copied" || bad "settings link rc=$rc" "$out"

# 29: a T3 runtime with an absolute symlink is refused; crius's global npmrc is not copied; --node-dir must be absolute
t3reset; ln -s /home/crius/t3/home/userdata "$CH/t3/home/runtime/versions/0.1.15/data"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"0.1.15 holds absolute symlinks"* ]] && [ ! -e "$TH/runtime/versions/0.1.15" ] && ok "runtime with an absolute symlink refused" || bad "runtime link rc=$rc" "$out"
rm "$CH/t3/home/runtime/versions/0.1.15/data"
mkdir -p "$CH/.nvm/versions/node/v24.21.0/etc"; echo '//registry.npmjs.org/:_authToken=npm_s3cret' > "$CH/.nvm/versions/node/v24.21.0/etc/npmrc"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ ! -e "$ND/etc/npmrc" ] && [ -d "$ND/etc" ] && ok "node copy leaves out etc/npmrc" || bad "npmrc rc=$rc" "$out"
out=$("$tool" t3 apply crius-next --node-dir nodes/v24.21.0 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"--node-dir must be an absolute path"* ]] && ok "relative --node-dir refused" || bad "relative node rc=$rc" "$out"

# 30: on the box crius cannot enter /home/t-<team> (0750), so a plain [ -L ] or [ -d ] on a team path is always false
# there; the fakes run as one user and cannot show it. Every test on a team path in the t3 stage goes through sudo test.
plain=$(awk '/^# ---- t3:/{on=1} /^cmd=\$\{1:-\}/{on=0} on' "$tool" | /usr/bin/grep -nE '\[ (! )?-[LdefOrwx] "\$(1|p|t3dir|t3home|settings|unitf|unitdir|dst|stage)[/"]')
[ -z "$plain" ] && ok "t3 stage tests team paths with sudo test only" || bad "plain test on a team path" "$plain"

# 16b: Legion's real crius unit starts T3 through its internal launcher (`t3 __service-launcher`, absolute path,
# T3_BOOT_SERVICE_UNIT set). The team's unit runs `t3 serve` (what the launcher runs) and copies no launcher env.
t3reset
sed -i -e 's|^ExecStart=.*|ExecStart=/home/crius/t3/home/runtime/versions/0.1.15/t3 __service-launcher|' "$DB/crius-unit"
printf '%s\n' 'Environment=T3_BOOT_SERVICE_UNIT=t3code.service' >> "$DB/crius-unit"
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && /usr/bin/grep -qxF "ExecStart=/home/t-crius-next/t3/home/runtime/versions/0.1.15/t3 serve" "$U" \
  && ! /usr/bin/grep -q -e '__service-launcher' -e 'T3_BOOT_SERVICE_UNIT' "$U" \
  && ok "a crius unit on the service launcher gives the team a serve unit" || bad "launcher rc=$rc" "$out $(cat "$U" 2>/dev/null)"

# 16c: crius-t3 (crius-host) runs $HOME/.t3/bin/t3 as the team user, as on the Mac. apply puts a launcher there that
# points the CLI at the team's own T3 home and runtime; check needs it; undo removes it.
t3reset
CLI=$T/.t3/bin/t3
want_cli=$(printf '%s\n' '#!/bin/sh' 'T3CODE_HOME=/home/t-crius-next/t3/home; export T3CODE_HOME' 'PATH=/usr/local/lib/crius/node-v24.21.0/bin:/usr/local/bin:/usr/bin:/bin; export PATH' 'exec /home/t-crius-next/t3/home/runtime/versions/0.1.15/t3 "$@"')
out=$("$tool" t3 apply crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ "$(cat "$CLI" 2>/dev/null)" = "$want_cli" ] && [ "$(m "$CLI")" = "t-crius-next:t-crius-next 700" ] \
  && [[ $out == *"OK      $CLI"* ]] && ok "t3 apply puts the team's t3 launcher where crius-t3 looks" || bad "cli rc=$rc" "$out | $(cat "$CLI" 2>/dev/null) | $(m "$CLI")"
echo 'exec /bin/sh' > "$CLI"
out=$("$tool" t3 check crius-next 2>&1); rc=$?
[ $rc = 1 ] && [[ $out == *"MISSING $CLI"* ]] && ok "t3 check fails on a changed launcher" || bad "cli check rc=$rc" "$out"
out=$("$tool" t3 undo crius-next 2>&1); rc=$?
[ $rc = 0 ] && [ ! -e "$CLI" ] && [ ! -e "$T/.t3" ] && ok "t3 undo removes the launcher and its folders" || bad "cli undo rc=$rc" "$out"

# 16: the script itself parses, and passes shellcheck when it is installed
bash -n "$tool" && ok "bash -n" || bad "bash -n" ""
if command -v shellcheck >/dev/null; then
  out=$(shellcheck -S warning "$tool" 2>&1); rc=$?
  [ $rc = 0 ] && ok "shellcheck" || bad "shellcheck rc=$rc" "$out"
else echo "SKIP shellcheck (not installed)"; fi

echo "box-fence-team: $pass passed, $fail failed"
[ $fail = 0 ] && [ $pass -gt 0 ]
