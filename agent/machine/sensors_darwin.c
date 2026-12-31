//go:build darwin && cgo

#include "sensors_darwin.h"

#include <CoreFoundation/CoreFoundation.h>
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>

// kIOHIDEventTypeTemperature and the field of its value; the usage page and usage are those of Apple's sensors.
#define TEMPERATURE_EVENT 15
#define TEMPERATURE_FIELD (TEMPERATURE_EVENT << 16)
#define SENSOR_PAGE 0xff00
#define SENSOR_USAGE 5

typedef struct {
    CFTypeRef (*create)(CFAllocatorRef);
    int (*set_matching)(CFTypeRef, CFDictionaryRef);
    CFArrayRef (*copy_services)(CFTypeRef);
    CFTypeRef (*copy_event)(CFTypeRef, int64_t, int32_t, int64_t);
    CFTypeRef (*copy_property)(CFTypeRef, CFStringRef);
    double (*float_value)(CFTypeRef, int32_t);
} hid_functions;

static void *find(const char *name, const char *suffix) {
    char full[128];
    snprintf(full, sizeof full, "%s%s", name, suffix);
    return dlsym(RTLD_DEFAULT, full);
}

static int find_all(hid_functions *hid, const char *suffix) {
    hid->create = find("IOHIDEventSystemClientCreate", suffix);
    hid->set_matching = find("IOHIDEventSystemClientSetMatching", suffix);
    hid->copy_services = find("IOHIDEventSystemClientCopyServices", suffix);
    hid->copy_event = find("IOHIDServiceClientCopyEvent", suffix);
    hid->copy_property = find("IOHIDServiceClientCopyProperty", suffix);
    hid->float_value = find("IOHIDEventGetFloatValue", suffix);
    return hid->create && hid->set_matching && hid->copy_services && hid->copy_event && hid->copy_property && hid->float_value;
}

static void match_sensors(const hid_functions *hid, CFTypeRef client) {
    int page = SENSOR_PAGE, usage = SENSOR_USAGE;
    CFNumberRef numbers[] = {CFNumberCreate(NULL, kCFNumberIntType, &page), CFNumberCreate(NULL, kCFNumberIntType, &usage)};
    const void *keys[] = {CFSTR("PrimaryUsagePage"), CFSTR("PrimaryUsage")};
    CFDictionaryRef matching = CFDictionaryCreate(NULL, keys, (const void **)numbers, 2, &kCFTypeDictionaryKeyCallBacks,
                                                  &kCFTypeDictionaryValueCallBacks);
    hid->set_matching(client, matching);
    CFRelease(matching);
    CFRelease(numbers[0]);
    CFRelease(numbers[1]);
}

static int read_sensor(const hid_functions *hid, CFTypeRef service, sensor_value *value) {
    CFTypeRef event = hid->copy_event(service, TEMPERATURE_EVENT, 0, 0);
    if (event == NULL) return 0;
    value->celsius = hid->float_value(event, TEMPERATURE_FIELD);
    CFRelease(event);
    value->name[0] = '\0';
    CFTypeRef name = hid->copy_property(service, CFSTR("Product"));
    if (name == NULL) return 1;
    if (CFGetTypeID(name) != CFStringGetTypeID() ||
        !CFStringGetCString(name, value->name, SENSOR_NAME_SIZE, kCFStringEncodingUTF8)) {
        value->name[0] = '\0';
    }
    CFRelease(name);
    return 1;
}

int sensors_read(const char *suffix, sensor_value *values, int room) {
    hid_functions hid;
    if (!find_all(&hid, suffix)) return SENSORS_NO_FUNCTION;
    CFTypeRef client = hid.create(kCFAllocatorDefault);
    if (client == NULL) return SENSORS_NO_CLIENT;
    match_sensors(&hid, client);
    int count = SENSORS_NO_LIST;
    CFArrayRef services = hid.copy_services(client);
    if (services != NULL && CFGetTypeID(services) == CFArrayGetTypeID()) {
        count = 0;
        for (CFIndex i = 0; i < CFArrayGetCount(services) && count < room; i++) {
            count += read_sensor(&hid, CFArrayGetValueAtIndex(services, i), &values[count]);
        }
    }
    if (services != NULL) CFRelease(services);
    CFRelease(client);
    return count;
}
