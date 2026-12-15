#include <stdint.h>
#include <stddef.h>
#include <stdbool.h>

char *cu_permissions(int request);
char *cu_windows(int offset, int limit, int includeAuxiliary);
char *cu_inspect(int pid, int depth, int limit);
int cu_frontmost_pid(void);
int cu_point_pid(double x, double y);
void cu_main_display_bounds(double *x, double *y, double *width, double *height, size_t *pixelWidth, size_t *pixelHeight);
int cu_live_click(double pixelX, double pixelY, bool showCursor);
int cu_focus(int pid, bool allowAccessory);
int cu_press(int index);
const char *cu_save_file(const char *filename, const char *directory);
int cu_click(int pid, double x, double y, int button, int count);
int cu_scroll(int pid, double x, double y, int dx, int dy);
int cu_drag(int pid, double x, double y, double endX, double endY);
int cu_key(int pid, int code, uint64_t flags);
int cu_type(int pid, const uint16_t *text, int count);
unsigned char *cu_capture(uint32_t windowID, size_t *length, char **failure);
unsigned char *cu_capture_screen(size_t *length, char **failure);

char *cu_apps(int offset, int limit);
char *cu_app(const char *identifier);
int cu_action(int pid, int index, const char *action);
int cu_set_value(int pid, int index, const char *value);
int cu_select_text(int pid, int index, const char *text, const char *prefix, const char *suffix, int mode);
int cu_element_position(int pid, int index, double *x, double *y);
int cu_paste(int pid, const char *text, const char *format, const char *html, bool sensitive);
int cu_options_click(int pid, uint32_t windowID, double x, double y, int button, int count, uint64_t flags, uint32_t milliseconds);
int cu_options_key(int pid, int code, uint64_t flags, uint32_t milliseconds);
int cu_hid_key(int code, uint64_t flags, uint32_t milliseconds);
char *cu_app_window(int pid, uint32_t windowID, const char *title);
int cu_scroll_units(int pid, double x, double y, int dx, int dy, int pixels);

void cu_cursor_run(bool show);
void cu_cursor_move(double x, double y);
void cu_cursor_click(double x, double y);
void cu_cursor_slide(double x, double y);
double cu_cursor_progress(double t);
int cu_drag_glide(int pid, double x, double y, double endX, double endY);

#define CU_EVENT_TAG 0x5549484C495645LL

const char *cu_live_start(bool mic, bool voice);
bool cu_live_play(const unsigned char *data, int length);
bool cu_live_playing(void);
void cu_live_finish(void);
void cu_live_highlight(double x, double y, double w, double h, const char *label);
bool cuLiveAllowsInput(void);
// cu_seconds_since_input returns seconds since the last physical keyboard or
// mouse event (HID system state). keep-front uses it to pause while the user
// is actively typing or moving the mouse, which cuLiveAllowsInput misses for
// keyboard-only activity.
double cu_seconds_since_input(void);
