// The macOS signals, as raw values; decode.go gives them their meaning. Everything except signals_wake is called from the one OS thread that opened the source.
#ifndef CI_SCOPE_SOURCE_DARWIN_H
#define CI_SCOPE_SOURCE_DARWIN_H

// The registry entry of a screen that is connected to one of the display pipes of Apple silicon.
#define SCREEN_CLASS "DCPAVServiceProxy"

typedef struct signals_source signals_source;

// Each field is -1 when it cannot be read.
typedef struct {
    int lid_closed;         // 0 or 1
    int on_ac;              // 0 or 1
    int charge;             // of the internal battery, in the unit of capacity
    int capacity;
    int displays_online;    // in the window server, virtual ones included
    int displays_built_in;  // of those
    int thermal_pressure;   // OSThermalPressureLevel, 0 to 4
} signals_reading;

// Registers for the lid, display and sleep notices on the run loop of this thread. NULL on failure; *failed then names what failed.
signals_source *signals_open(const char **failed);

// Also listens to a notify(3) name. Returns 0 on failure.
int signals_listen(signals_source *source, const char *name);

// Waits for a notice or signals_wake, at most `seconds`. Returns 1 for a notice, 0 when the time ran out, and -1 when
// the run loop has nothing to wait for any more.
int signals_wait(signals_source *source, double seconds);

signals_reading signals_read(signals_source *source);

// Counts the external screens in the kernel's registry and those of unknown location; both are -1 when it cannot be read.
void signals_screens(const char *service_class, int *external_screens, int *unreadable_screens);

// Ends a signals_wait, also one that has not begun yet. The only call allowed from another thread.
void signals_wake(signals_source *source);

void signals_close(signals_source *source);

#endif
