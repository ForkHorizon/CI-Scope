// Reads the process table of macOS and moves processes into its background band.
package agent

import "golang.org/x/sys/unix"

// zombieState is SZOMB of <sys/proc.h>: the process has ended, its parent has not asked for its exit yet.
const zombieState = 5

// PRIO_DARWIN_PROCESS and PRIO_DARWIN_BG of <sys/resource.h>.
const (
	darwinProcess = 4
	darwinBG      = 0x1000
)

// setBackground moves a process into the background band, where it runs on efficiency cores only and its disk access is
// slowed down, or takes back an earlier call. A band that the process chose for itself stays. Children that it starts from
// then on inherit this one and keep it when the parent is taken back. A call during an exec of the process is lost
// without an error.
func setBackground(pid int, on bool) error {
	band := 0
	if on {
		band = darwinBG
	}
	return unix.Setpriority(darwinProcess, pid, band)
}

func processTable() ([]process, error) {
	rows, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	table := make([]process, 0, len(rows))
	for _, row := range rows {
		pid := int(row.Proc.P_pid)
		// Fails for a process that has just ended; 0 is no session of ours.
		session, _ := unix.Getsid(pid)
		table = append(table, process{pid: pid, parent: int(row.Eproc.Ppid), group: int(row.Eproc.Pgid),
			session: max(session, 0), started: row.Proc.P_starttime.Nano(), zombie: row.Proc.P_stat == zombieState})
	}
	return table, nil
}

func ownSession() int {
	session, _ := unix.Getsid(0)
	return session
}
