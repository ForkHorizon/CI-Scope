// The temperature sensors, through functions of IOKit that Apple does not document. They are looked up at run time, so a macOS without them costs the temperatures and nothing else.
#ifndef CI_SCOPE_SENSORS_DARWIN_H
#define CI_SCOPE_SENSORS_DARWIN_H

#define SENSOR_NAME_SIZE 64

typedef struct {
    char name[SENSOR_NAME_SIZE];
    double celsius;
} sensor_value;

#define SENSORS_NO_FUNCTION (-1)
#define SENSORS_NO_CLIENT (-2)
#define SENSORS_NO_LIST (-3)

// Fills at most `room` values and returns their number, or one of the codes above. `suffix` is added to the name of each
// function; anything but "" makes them missing.
int sensors_read(const char *suffix, sensor_value *values, int room);

#endif
