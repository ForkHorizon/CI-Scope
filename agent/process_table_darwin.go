// Reads the process table of macOS.
package agent

import "golang.org/x/sys/unix"

// zombieState is SZOMB of <sys/proc.h>: the process has ended, its parent has not asked for its exit yet.
const zombieState = 5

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
