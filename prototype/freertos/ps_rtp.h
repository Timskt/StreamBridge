#ifndef STREAMBRIDGE_PS_RTP_H
#define STREAMBRIDGE_PS_RTP_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define SB_RTP_HEADER 12u
#define SB_RTP_PAYLOAD 1400u
#define SB_PS_LIMIT (8ul * 1024ul * 1024ul)

typedef struct {
    const uint8_t *data;
    size_t size;
} sb_span;

/* One already multiplexed PS access unit. Spans are borrowed for this call. */
typedef struct {
    const sb_span *spans;
    size_t count;
    uint32_t timestamp90k;
    bool video;
    bool random_access; /* Independently decodable video, including headers. */
    bool discontinuity;
} sb_frame;

/* Copy the packet to a bounded queue and return immediately. False means
 * congestion. The packet is reused as soon as the callback returns. */
typedef bool (*sb_try_send)(void *context, const uint8_t *packet, size_t size);

/* Zero-initialize before assigning endpoint parameters. A new output waits
 * for random access. All counters and RTP numbers wrap naturally. */
typedef struct {
    sb_try_send try_send;
    void *context;
    uint32_t ssrc;
    uint32_t congestion;
    uint32_t skipped;
    uint16_t sequence;
    uint8_t payload_type;
    bool ready;
} sb_target;

typedef struct {
    uint8_t packet[SB_RTP_HEADER + SB_RTP_PAYLOAD];
} sb_scratch;

/* Single owner, synchronous and non-reentrant. Returns false on invalid
 * input before any output or state change. Delivery is per target. */
bool sb_fanout(sb_scratch *scratch, size_t payload_limit, sb_target *targets,
               size_t count, const sb_frame *frame);

#endif
