//go:build darwin && cgo

// No callback here calls Go: it queues the notice and ends power_wait, after which the Go loop answers it.
#include "power_darwin.h"

#include <CoreFoundation/CoreFoundation.h>
#include <IOKit/IOKitLib.h>
#include <IOKit/IOMessage.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <stdlib.h>

#define MAX_EVENTS 16

struct power_source {
    CFRunLoopRef loop;
    CFRunLoopSourceRef wake;
    io_connect_t connection;
    IONotificationPortRef port;
    io_object_t notice;
    power_event events[MAX_EVENTS];
    int count;
};

static void on_wake(void *info) { (void)info; }

static void on_power(void *context, io_service_t service, natural_t type, void *argument) {
    (void)service;
    power_source *source = context;
    int message = type == kIOMessageCanSystemSleep     ? POWER_CAN_SLEEP
                  : type == kIOMessageSystemWillSleep  ? POWER_WILL_SLEEP
                  : type == kIOMessageSystemHasPoweredOn ? POWER_WOKE
                                                         : 0;
    if (message == 0) return;
    if (source->count == MAX_EVENTS) {
        if (message != POWER_WOKE) power_allow(source, (long)argument);
        return;
    }
    source->events[source->count++] = (power_event){message, (long)argument};
}

power_source *power_open(const char **failed) {
    power_source *source = calloc(1, sizeof *source);
    if (source == NULL) {
        *failed = "memory";
        return NULL;
    }
    source->loop = CFRunLoopGetCurrent();
    CFRunLoopSourceContext context = {.perform = on_wake};
    source->wake = CFRunLoopSourceCreate(NULL, 0, &context);
    if (source->wake == NULL) {
        *failed = "the wake source";
        power_close(source);
        return NULL;
    }
    CFRunLoopAddSource(source->loop, source->wake, kCFRunLoopDefaultMode);
    source->connection = IORegisterForSystemPower(source, &source->port, on_power, &source->notice);
    if (source->connection == MACH_PORT_NULL) {
        *failed = "the sleep notices";
        power_close(source);
        return NULL;
    }
    CFRunLoopAddSource(source->loop, IONotificationPortGetRunLoopSource(source->port), kCFRunLoopDefaultMode);
    return source;
}

int power_wait(power_source *source) {
    (void)source;
    SInt32 ended = CFRunLoopRunInMode(kCFRunLoopDefaultMode, 3600, true);
    return ended == kCFRunLoopRunHandledSource || ended == kCFRunLoopRunTimedOut ? 0 : -1;
}

int power_next(power_source *source, power_event *event) {
    if (source->count == 0) return 0;
    *event = source->events[0];
    source->count--;
    for (int i = 0; i < source->count; i++) source->events[i] = source->events[i + 1];
    return 1;
}

int power_receive(uint32_t type, long notification, power_event *event) {
    power_source source = {0};
    on_power(&source, IO_OBJECT_NULL, type, (void *)notification);
    return power_next(&source, event);
}

void power_allow(power_source *source, long notification) { IOAllowPowerChange(source->connection, notification); }

void power_wake(power_source *source) {
    CFRunLoopSourceSignal(source->wake);
    CFRunLoopWakeUp(source->loop);
}

void power_close(power_source *source) {
    if (source->connection != MACH_PORT_NULL) {
        IODeregisterForSystemPower(&source->notice);
        IOServiceClose(source->connection);
        IONotificationPortDestroy(source->port);
    }
    if (source->wake != NULL) {
        CFRunLoopRemoveSource(source->loop, source->wake, kCFRunLoopDefaultMode);
        CFRelease(source->wake);
    }
    free(source);
}

int power_capabilities(void) {
    io_service_t root = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("IOPMrootDomain"));
    if (root == IO_OBJECT_NULL) return -1;
    CFTypeRef value = IORegistryEntryCreateCFProperty(root, CFSTR("System Capabilities"), NULL, 0);
    IOObjectRelease(root);
    if (value == NULL) return -1;
    int capabilities = -1;
    if (CFGetTypeID(value) != CFNumberGetTypeID() || !CFNumberGetValue(value, kCFNumberIntType, &capabilities)) capabilities = -1;
    CFRelease(value);
    return capabilities;
}

int hold_take(const char *name, uint32_t *hold) {
    CFStringRef text = CFStringCreateWithCString(NULL, name, kCFStringEncodingUTF8);
    if (text == NULL) return kIOReturnNoMemory;
    IOPMAssertionID id = kIOPMNullAssertionID;
    IOReturn result = IOPMAssertionCreateWithName(kIOPMAssertPreventUserIdleSystemSleep, kIOPMAssertionLevelOn, text, &id);
    CFRelease(text);
    *hold = id;
    return result;
}

int hold_release(uint32_t hold) {
    IOReturn result = IOPMAssertionRelease(hold);
    return result == kIOReturnNotFound ? kIOReturnSuccess : result;
}
