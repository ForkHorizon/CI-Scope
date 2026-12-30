//go:build darwin && cgo

// No callback here calls Go: a callback only ends signals_wait, after which the Go loop reads every signal again.
#include "source_darwin.h"

#include <CoreFoundation/CoreFoundation.h>
#include <CoreGraphics/CoreGraphics.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOMessage.h>
#include <IOKit/ps/IOPSKeys.h>
#include <IOKit/ps/IOPowerSources.h>
#include <IOKit/pwr_mgt/IOPM.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <limits.h>
#include <notify.h>
#include <stdlib.h>

#define THERMAL_KEY "com.apple.system.thermalpressurelevel"
#define MAX_NOTICES 8
#define MAX_DISPLAYS 32

// One notify(3) name on the run loop.
typedef struct {
    int token;
    CFMachPortRef port;
    CFRunLoopSourceRef input;
} notice;

struct signals_source {
    CFRunLoopRef loop;
    CFRunLoopSourceRef wake;
    io_service_t root_domain;
    IONotificationPortRef port;
    io_object_t lid_notice;
    io_iterator_t display_notices[4];
    int display_notice_count;
    io_connect_t sleep_connection;
    IONotificationPortRef sleep_port;
    io_object_t sleep_notice;
    int thermal_token;
    notice notices[MAX_NOTICES];
    int notice_count;
};

static void on_wake(void *info) { (void)info; }

static void on_lid(void *context, io_service_t service, natural_t type, void *argument) {
    (void)context, (void)service, (void)type, (void)argument;
}

static void on_notice(CFMachPortRef port, void *message, CFIndex size, void *info) {
    (void)port, (void)message, (void)size, (void)info;
}

// A notice is only sent again once its iterator is empty.
static void on_display(void *context, io_iterator_t iterator) {
    (void)context;
    io_object_t service;
    while ((service = IOIteratorNext(iterator)) != IO_OBJECT_NULL) {
        IOObjectRelease(service);
    }
}

// Sleep is answered at once: an unanswered notice delays the sleep of the Mac by 30 s.
static void on_sleep_or_wake(void *context, io_service_t service, natural_t type, void *argument) {
    (void)service;
    signals_source *source = context;
    if (type == kIOMessageCanSystemSleep || type == kIOMessageSystemWillSleep) {
        IOAllowPowerChange(source->sleep_connection, (long)argument);
    }
}

static void listen(signals_source *source, CFRunLoopSourceRef input) {
    CFRunLoopAddSource(source->loop, input, kCFRunLoopDefaultMode);
}

static int open_wake(signals_source *source) {
    CFRunLoopSourceContext context = {.perform = on_wake};
    source->wake = CFRunLoopSourceCreate(NULL, 0, &context);
    if (source->wake == NULL) return 0;
    listen(source, source->wake);
    return 1;
}

static int open_lid(signals_source *source) {
    source->root_domain = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("IOPMrootDomain"));
    source->port = IONotificationPortCreate(kIOMainPortDefault);
    if (source->root_domain == IO_OBJECT_NULL || source->port == NULL) return 0;
    listen(source, IONotificationPortGetRunLoopSource(source->port));
    return IOServiceAddInterestNotification(source->port, source->root_domain, kIOGeneralInterest, on_lid, NULL,
                                            &source->lid_notice) == KERN_SUCCESS;
}

// The CoreGraphics reconfiguration callback only fires in a process that handles window server events, which the agent
// does not. These kernel services come and go with a connected screen: Apple silicon, then Intel.
static int open_displays(signals_source *source) {
    const char *classes[] = {SCREEN_CLASS, "IODisplayConnect"};
    const char *notices[] = {kIOFirstMatchNotification, kIOTerminatedNotification};
    for (int i = 0; i < 4; i++) {
        io_iterator_t *iterator = &source->display_notices[source->display_notice_count];
        if (IOServiceAddMatchingNotification(source->port, notices[i % 2], IOServiceMatching(classes[i / 2]), on_display,
                                             NULL, iterator) != KERN_SUCCESS) {
            return 0;
        }
        source->display_notice_count++;
        on_display(NULL, *iterator);
    }
    return 1;
}

static int open_sleep(signals_source *source) {
    source->sleep_connection = IORegisterForSystemPower(source, &source->sleep_port, on_sleep_or_wake, &source->sleep_notice);
    if (source->sleep_connection == MACH_PORT_NULL) return 0;
    listen(source, IONotificationPortGetRunLoopSource(source->sleep_port));
    return 1;
}

int signals_listen(signals_source *source, const char *name) {
    if (source->notice_count == MAX_NOTICES) return 0;
    notice *n = &source->notices[source->notice_count++];
    mach_port_t port = MACH_PORT_NULL;
    if (notify_register_mach_port(name, &port, 0, &n->token) != NOTIFY_STATUS_OK) {
        n->token = NOTIFY_TOKEN_INVALID;
        return 0;
    }
    n->port = CFMachPortCreateWithPort(NULL, port, on_notice, NULL, NULL);
    if (n->port == NULL) return 0;
    n->input = CFMachPortCreateRunLoopSource(NULL, n->port, 0);
    if (n->input == NULL) return 0;
    listen(source, n->input);
    return 1;
}

static int open_thermal(signals_source *source) {
    if (notify_register_check(THERMAL_KEY, &source->thermal_token) == NOTIFY_STATUS_OK) return 1;
    source->thermal_token = NOTIFY_TOKEN_INVALID;
    return 0;
}

signals_source *signals_open(const char **failed) {
    signals_source *source = calloc(1, sizeof *source);
    if (source == NULL) {
        *failed = "memory";
        return NULL;
    }
    source->loop = CFRunLoopGetCurrent();
    source->thermal_token = NOTIFY_TOKEN_INVALID;
    if (!open_wake(source)) *failed = "the wake source";
    else if (!open_lid(source)) *failed = "the lid notices";
    else if (!open_displays(source)) *failed = "the display notices";
    else if (!open_sleep(source)) *failed = "the sleep notices";
    else if (!open_thermal(source)) *failed = "the thermal level";
    else return source;
    signals_close(source);
    return NULL;
}

int signals_wait(signals_source *source, double seconds) {
    (void)source;
    switch (CFRunLoopRunInMode(kCFRunLoopDefaultMode, seconds, true)) {
        case kCFRunLoopRunHandledSource: return 1;
        case kCFRunLoopRunTimedOut: return 0;
        default: return -1;
    }
}

void signals_wake(signals_source *source) {
    CFRunLoopSourceSignal(source->wake);
    CFRunLoopWakeUp(source->loop);
}

static int read_lid(io_service_t root_domain) {
    CFTypeRef value = IORegistryEntryCreateCFProperty(root_domain, CFSTR(kAppleClamshellStateKey), NULL, 0);
    if (value == NULL) return -1;
    int closed = CFGetTypeID(value) == CFBooleanGetTypeID() ? CFBooleanGetValue(value) : -1;
    CFRelease(value);
    return closed;
}

static int number(CFDictionaryRef description, CFStringRef key) {
    int value = -1;
    CFTypeRef found = CFDictionaryGetValue(description, key);
    if (found == NULL || CFGetTypeID(found) != CFNumberGetTypeID()) return -1;
    return CFNumberGetValue(found, kCFNumberIntType, &value) ? value : -1;
}

static void read_charge(CFTypeRef info, CFArrayRef list, signals_reading *reading) {
    for (CFIndex i = 0; i < CFArrayGetCount(list); i++) {
        CFDictionaryRef description = IOPSGetPowerSourceDescription(info, CFArrayGetValueAtIndex(list, i));
        if (description == NULL) continue;
        CFTypeRef type = CFDictionaryGetValue(description, CFSTR(kIOPSTypeKey));
        if (type == NULL || !CFEqual(type, CFSTR(kIOPSInternalBatteryType))) continue;
        reading->charge = number(description, CFSTR(kIOPSCurrentCapacityKey));
        reading->capacity = number(description, CFSTR(kIOPSMaxCapacityKey));
        return;
    }
}

static void read_power(signals_reading *reading) {
    CFTypeRef info = IOPSCopyPowerSourcesInfo();
    if (info == NULL) return;
    CFStringRef providing = IOPSGetProvidingPowerSourceType(info);
    if (providing != NULL) {
        if (CFEqual(providing, CFSTR(kIOPMACPowerKey))) reading->on_ac = 1;
        // An emergency battery (UPS) is a battery too.
        else if (CFEqual(providing, CFSTR(kIOPMBatteryPowerKey)) || CFEqual(providing, CFSTR(kIOPMUPSPowerKey))) reading->on_ac = 0;
    }
    CFArrayRef list = IOPSCopyPowerSourcesList(info);
    if (list != NULL) {
        read_charge(info, list, reading);
        CFRelease(list);
    }
    CFRelease(info);
}

// CGGetOnlineDisplayList is not a cached copy: every call sends a message to the window server (measured on macOS 27:
// 1000 calls, 1002 messages).
static void read_displays(signals_reading *reading) {
    CGDirectDisplayID displays[MAX_DISPLAYS];
    uint32_t count = 0;
    if (CGGetOnlineDisplayList(MAX_DISPLAYS, displays, &count) != kCGErrorSuccess) return;
    int built_in = 0;
    for (uint32_t i = 0; i < count; i++) built_in += CGDisplayIsBuiltin(displays[i]) ? 1 : 0;
    reading->displays_online = (int)count;
    reading->displays_built_in = built_in;
}

// Every display pipe has a Location in the registry (disp0 Embedded, dispext0 and up External), and this service hangs
// on a pipe only while a screen is connected to it. A virtual display has no pipe.
void signals_screens(const char *service_class, int *external_screens, int *unreadable_screens) {
    *external_screens = *unreadable_screens = -1;
    io_iterator_t screens = IO_OBJECT_NULL;
    if (IOServiceGetMatchingServices(kIOMainPortDefault, IOServiceMatching(service_class), &screens) != KERN_SUCCESS) return;
    int external = 0, unreadable = 0;
    io_object_t screen;
    while ((screen = IOIteratorNext(screens)) != IO_OBJECT_NULL) {
        CFTypeRef location = IORegistryEntryCreateCFProperty(screen, CFSTR("Location"), NULL, 0);
        if (location != NULL && CFEqual(location, CFSTR("External"))) external++;
        else if (location == NULL || !CFEqual(location, CFSTR("Embedded"))) unreadable++;
        if (location != NULL) CFRelease(location);
        IOObjectRelease(screen);
    }
    // Without any such service there is no iterator at all. One turns invalid when the registry changed under it: the
    // count is then incomplete.
    if (screens == IO_OBJECT_NULL || IOIteratorIsValid(screens)) {
        *external_screens = external;
        *unreadable_screens = unreadable;
    }
    if (screens != IO_OBJECT_NULL) IOObjectRelease(screens);
}

static int read_thermal(int token) {
    uint64_t level = 0;
    if (notify_get_state(token, &level) != NOTIFY_STATUS_OK || level > INT_MAX) return -1;
    return (int)level;
}

signals_reading signals_read(signals_source *source) {
    signals_reading reading = {-1, -1, -1, -1, -1, -1, -1};
    reading.lid_closed = read_lid(source->root_domain);
    read_power(&reading);
    read_displays(&reading);
    reading.thermal_pressure = read_thermal(source->thermal_token);
    return reading;
}

static void drop(signals_source *source, CFRunLoopSourceRef input) {
    if (input == NULL) return;
    CFRunLoopRemoveSource(source->loop, input, kCFRunLoopDefaultMode);
    CFRelease(input);
}

void signals_close(signals_source *source) {
    for (int i = 0; i < source->notice_count; i++) {
        notice *n = &source->notices[i];
        drop(source, n->input);
        if (n->port != NULL) {
            CFMachPortInvalidate(n->port);
            CFRelease(n->port);
        }
        if (n->token != NOTIFY_TOKEN_INVALID) notify_cancel(n->token);
    }
    if (source->thermal_token != NOTIFY_TOKEN_INVALID) notify_cancel(source->thermal_token);
    if (source->sleep_connection != MACH_PORT_NULL) {
        IODeregisterForSystemPower(&source->sleep_notice);
        IOServiceClose(source->sleep_connection);
        IONotificationPortDestroy(source->sleep_port);
    }
    for (int i = 0; i < source->display_notice_count; i++) IOObjectRelease(source->display_notices[i]);
    if (source->lid_notice != IO_OBJECT_NULL) IOObjectRelease(source->lid_notice);
    if (source->port != NULL) IONotificationPortDestroy(source->port);
    if (source->root_domain != IO_OBJECT_NULL) IOObjectRelease(source->root_domain);
    drop(source, source->wake);
    free(source);
}
