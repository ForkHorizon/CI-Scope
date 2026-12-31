// The sleep notices of macOS, the wake state and the assertion against idle sleep. power_open to power_close are called from one OS thread, except power_wake.
#ifndef CI_SCOPE_POWER_DARWIN_H
#define CI_SCOPE_POWER_DARWIN_H

#include <stdint.h>

#define POWER_CAN_SLEEP 1
#define POWER_WILL_SLEEP 2
#define POWER_WOKE 3

typedef struct power_source power_source;

typedef struct {
    int message;
    long notification;  // for power_allow
} power_event;

// NULL on failure; *failed then names what failed.
power_source *power_open(const char **failed);

// Waits for a notice or power_wake. Returns -1 when the run loop has nothing to wait for any more.
int power_wait(power_source *source);

// Takes the oldest notice; 0 when there is none.
int power_next(power_source *source, power_event *event);

// What a system message becomes: hands it to the callback of a source that is not open. For tests.
int power_receive(uint32_t type, long notification, power_event *event);

// Lets the Mac go on to sleep. POWER_CAN_SLEEP and POWER_WILL_SLEEP must be answered with it: without an answer the sleep is delayed by 30 s.
void power_allow(power_source *source, long notification);

// Ends a power_wait, also one that has not begun yet. Allowed from another thread.
void power_wake(power_source *source);

void power_close(power_source *source);

// What the system can do now, as bits (1 processor, 2 graphics); -1 when it cannot be read.
int power_capabilities(void);

// Both return 0 or an IOReturn. The assertion prevents only idle sleep, and the system drops it when the process ends.
int hold_take(const char *name, uint32_t *hold);
int hold_release(uint32_t hold);

#endif
