#include "ps_rtp.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static sb_scratch work;
static const uint8_t ps[] = {0, 0, 1, 0xba, 0x44, 0x22, 0, 0, 1, 0xe0, 7, 8, 9};

typedef struct {
    uint8_t packets[8][32];
    size_t sizes[8];
    size_t accepted;
    size_t reject_at;
} sink;

static bool capture(void *context, const uint8_t *packet, size_t size)
{
    sink *s = context;
    if (s->accepted == s->reject_at) {
        return false;
    }
    assert(s->accepted < 8 && size <= sizeof(s->packets[0]));
    memcpy(s->packets[s->accepted], packet, size);
    s->sizes[s->accepted++] = size;
    return true;
}

static void test_sessions(void)
{
    sink slow = {.reject_at = 1}, fast = {.reject_at = 8};
    sb_target targets[] = {
        {.try_send = capture, .context = &slow, .ssrc = 1, .payload_type = 98},
        {.try_send = capture, .context = &fast, .ssrc = 0x10203040,
         .sequence = 65535, .payload_type = 96}
    };
    const sb_span parts[] = {{ps, 2}, {NULL, 0}, {ps + 2, 7}, {ps + 9, 4}, {NULL, 0}};
    sb_frame f = {.spans = parts, .count = 5, .timestamp90k = UINT32_MAX, .video = true};
    assert(sb_fanout(&work, 5, targets, 2, &f));
    assert(!fast.accepted && !slow.accepted && targets[0].skipped == 1);

    f.random_access = true;
    assert(sb_fanout(&work, 5, targets, 2, &f));
    assert(slow.accepted == 1 && targets[0].congestion == 1 && !targets[0].ready);
    assert(fast.accepted == 3 && targets[1].ready && targets[1].sequence == 2);
    const uint8_t expected[] = {0x80, 96, 255, 255, 255, 255, 255, 255, 16, 32, 48, 64};
    assert(memcmp(fast.packets[0], expected, sizeof(expected)) == 0);
    assert(fast.packets[1][2] == 0 && fast.packets[1][3] == 0);
    assert(fast.packets[1][1] == 96 && fast.packets[2][1] == (96 | 0x80));
    for (size_t i = 0; i < 3; ++i) {
        size_t n = i == 2 ? 3 : 5;
        assert(fast.sizes[i] == n + SB_RTP_HEADER);
        assert(memcmp(fast.packets[i] + SB_RTP_HEADER, ps + i*5, n) == 0);
    }
    assert(slow.packets[0][1] == 98 && slow.packets[0][11] == 1);

    /* Only the fast target continues with dependent video and audio. */
    slow.reject_at = 8;
    f.timestamp90k = 0;
    f.random_access = false;
    assert(sb_fanout(&work, sizeof(ps), targets, 2, &f));
    assert(fast.packets[3][1] == (96 | 0x80));
    assert(memcmp(fast.packets[3] + 4, "\0\0\0\0", 4) == 0);
    f.video = false;
    assert(sb_fanout(&work, sizeof(ps), targets, 2, &f));
    assert(fast.accepted == 5 && fast.packets[4][1] == 96);
    assert(slow.accepted == 1 && targets[0].skipped == 3);

    f.video = true;
    f.random_access = true;
    assert(sb_fanout(&work, sizeof(ps), targets, 2, &f));
    assert(slow.accepted == 2 && slow.packets[1][3] == 2 && targets[0].ready);
    f.discontinuity = true;
    f.random_access = false;
    assert(sb_fanout(&work, sizeof(ps), targets, 2, &f));
    assert(!targets[0].ready && !targets[1].ready && fast.accepted == 6);
    f.random_access = true;
    assert(sb_fanout(&work, sizeof(ps), targets, 2, &f));
    assert(slow.accepted == 3 && fast.accepted == 7);
}

static void test_validation(void)
{
    sink s = {.reject_at = 8};
    sb_target targets[] = {{.try_send = capture, .context = &s, .payload_type = 96},
                           {.try_send = capture, .context = &s, .payload_type = 128}};
    sb_span parts[] = {{ps, 4}, {ps + 4, 9}};
    sb_frame f = {.spans = parts, .count = 2, .video = true, .random_access = true};
    assert(!sb_fanout(&work, 4, targets, 2, &f));
    assert(!sb_fanout(&work, 0, targets, 1, &f));
    assert(!sb_fanout(&work, SB_RTP_PAYLOAD + 1, targets, 1, &f));
    parts[1].data = NULL;
    assert(!sb_fanout(&work, 4, targets, 1, &f));
    parts[1] = (sb_span){ps, SIZE_MAX};
    assert(!sb_fanout(&work, 4, targets, 1, &f));
    f.count = 0;
    assert(!sb_fanout(&work, 4, targets, 1, &f));
    assert(!targets[0].ready && !targets[0].sequence && !s.accepted);
}

static size_t checked;

static bool verify(void *context, const uint8_t *packet, size_t size)
{
    size_t total = *(size_t *)context;
    size_t n = total - checked;
    if (n > SB_RTP_PAYLOAD) {
        n = SB_RTP_PAYLOAD;
    }
    assert(size == SB_RTP_HEADER + n);
    assert((packet[1] & 0x80) == (checked + n == total ? 0x80 : 0));
    for (size_t i = 0; i < n; ++i) {
        assert(packet[SB_RTP_HEADER + i] == (uint8_t)(checked + i));
    }
    checked += n;
    return true;
}

static void test_large_frame(void)
{
    /* Reuse a 4 KiB pattern to exercise 8 MiB without allocating a full PS. */
    static uint8_t pattern[4096];
    static sb_span parts[SB_PS_LIMIT / sizeof(pattern)];
    size_t total = SB_PS_LIMIT;
    for (size_t i = 0; i < sizeof(pattern); ++i) {
        pattern[i] = (uint8_t)i;
    }
    for (size_t i = 0; i < sizeof(parts)/sizeof(parts[0]); ++i) {
        parts[i] = (sb_span){pattern, sizeof(pattern)};
    }
    sb_frame f = {.spans = parts, .count = sizeof(parts)/sizeof(parts[0]),
                  .video = true, .random_access = true};
    sb_target t = {.try_send = verify, .context = &total, .payload_type = 96};
    assert(sb_fanout(&work, SB_RTP_PAYLOAD, &t, 1, &f));
    assert(checked == total && t.sequence == (total + SB_RTP_PAYLOAD - 1)/SB_RTP_PAYLOAD);
    printf("%zu bytes, %u RTP packets\n", total, (unsigned)t.sequence);
}

int main(void)
{
    test_sessions();
    test_validation();
    test_large_frame();
    printf("PASS scratch=%zu target=%zu frame=%zu span=%zu\n",
           sizeof(sb_scratch), sizeof(sb_target), sizeof(sb_frame), sizeof(sb_span));
    return 0;
}
