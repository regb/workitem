package ssh

// stopSlotScript marks the slot $1 stopped, so that no exec starts in it,
// and ends every process of it that slotProcesses finds. Each is asked to
// end once, then killed. What was found stays the slot's while it runs, even
// when the end of its parent took away what it was found by.
const stopSlotScript = slotProcesses + `[ -d "$1" ] || exit 0
: > "$1/stopped" || exit 1
seen=; begun=$(date +%s)
while p=$(processes "$1" $seen) && [ -n "$p" ]; do
  waited=$(($(date +%s)-begun))
  if [ $waited -ge 10 ]; then echo "processes of the slot do not end:" $p >&2; exit 1; fi
  if [ $waited -ge 3 ]; then kill -KILL $p 2>/dev/null; fi
  for q in $p; do
    case " $seen " in *" $q "*) ;; *) kill -TERM $q 2>/dev/null; seen="$seen $q" ;; esac
  done
  sleep 0.1
done
rm -rf "$1/exec"
`

// slotProcesses defines processes, which prints the processes of the slot
// $1, given those it found before.
//
// Where /proc is, those are the processes that carry the slot's directory in
// DirVariable. macOS tells a process's environment too, but hides that of
// the programs Apple ships (sh and sleep among them). There, the slot's
// processes are:
//
//   - those that carry the variable, or were found before;
//   - those an exec recorded, and once one exited, its process group;
//   - an orphan that hides its environment and works in the slot's
//     directory. One that shows an environment without the variable is
//     somebody else's, such as a terminal's server;
//   - the descendants of all these, and the groups they lead.
//
// It misses an Apple program that outlived its parents, left their groups
// and works outside of the slot.
const slotProcesses = `processes() {
  if [ -d /proc/self ]; then
    for e in /proc/[0-9]*/environ; do
      [ -r "$e" ] && { tr '\0' '\n' < "$e"; } 2>/dev/null | grep -qxF "` + DirVariable + `=$1" && { e=${e#/proc/}; echo "${e%/environ}"; }
    done
    return 0
  fi
  me=$(id -u)
  {
    echo "== clock"; date +%s; sysctl -n kern.boottime 2>/dev/null
    echo "== ps"; ps -xww -U "$me" -o pid=,ppid=,pgid=,stat=,etime=,command=
    echo "== env"; ps -xEww -U "$me" -o pid=,command=
    echo "== cwd"; lsof -w -a -u "$me" -d cwd -Fpn
    echo "== records"
    for f in "$1"/exec/*.pid; do [ -f "$f" ] && echo "$(cat "$f") $(stat -f %m "$f")"; done
    echo "== found"; shift; for q in "$@"; do echo "$q"; done
  } 2>/dev/null | WI_FIND=$1 awk '
    function seconds(t,  n, f, days) {
      if (split(t, f, "-") == 2) { days = f[1]; t = f[2] }
      n = split(t, f, ":")
      return days*86400 + (n == 3 ? f[1]*3600 : 0) + f[n-1]*60 + f[n]
    }
    BEGIN { dir = ENVIRON["WI_FIND"] }
    /^== [a-z]+$/ { part = $2; line = 0; next }
    { line++ }
    part == "clock" { if (line == 1) now = $1; else { sub(/^[^=]*= */, ""); boot = $0+0 } }
    part == "ps" && $4 !~ /^Z/ {
      pid = $1; parent[pid] = $2; group[pid] = $3; started[pid] = now - seconds($5)
      sub(/^ *[0-9]+ +[0-9]+ +[0-9]+ +[^ ]+ +[^ ]+ /, ""); command[pid] = $0
    }
    part == "env" && ($1 in parent) {
      pid = $1; sub(/^ *[0-9]+ /, "")
      if (index($0, command[pid]) == 1) $0 = substr($0, length(command[pid]) + 1)
      if ($0 ~ /^ *$/) hides[pid] = 1
      else if (index(" " $0 " ", " ` + DirVariable + `=" dir " ")) found[pid] = 1
    }
    part == "cwd" && /^p/ { at = substr($0, 2) }
    part == "cwd" && /^n/ && parent[at] == 1 && (at in hides) && index(substr($0, 2) "/", dir "/") == 1 { found[at] = 1 }
    part == "records" && NF == 2 && $2 >= boot {
      if (!($1 in parent)) led[$1] = 1
      else if (started[$1] <= $2 + 2) found[$1] = 1
    }
    part == "found" && ($1 in parent) { found[$1] = 1 }
    END {
      do {
        more = 0
        for (pid in parent) {
          if (pid in found) continue
          if ((parent[pid] in found) || (group[pid] in found) || (group[pid] in led)) { found[pid] = 1; more = 1 }
        }
      } while (more)
      for (pid in found) if (pid > 1) print pid
    }'
  return 0
}
`
