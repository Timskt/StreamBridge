#include "ps_rtp.h"

_Static_assert(SIZE_MAX >= SB_PS_LIMIT, "PS size requires a 32-bit or wider size_t");

static void put32(uint8_t *dst, uint32_t value)
{
    dst[0] = (uint8_t)(value >> 24);
    dst[1] = (uint8_t)(value >> 16);
    dst[2] = (uint8_t)(value >> 8);
    dst[3] = (uint8_t)value;
}

static size_t frame_size(const sb_frame *frame)
{
    if (!frame || !frame->spans || (frame->random_access && !frame->video)) {
        return 0;
    }
    size_t total = 0;
    for (size_t i = 0; i < frame->count; ++i) {
        const sb_span *part = &frame->spans[i];
        if ((part->size && !part->data) || part->size > SB_PS_LIMIT - total) {
            return 0;
        }
        total += part->size;
    }
    return total;
}

bool sb_fanout(sb_scratch *scratch, size_t payload_limit, sb_target *targets,
               size_t count, const sb_frame *frame)
{
    if (!scratch || !targets || !count || !payload_limit || payload_limit > SB_RTP_PAYLOAD) {
        return false;
    }
    size_t remaining = frame_size(frame);
    if (!remaining) {
        return false;
    }
    for (size_t i = 0; i < count; ++i) {
        if (!targets[i].try_send || targets[i].payload_type > 127) {
            return false;
        }
    }

    size_t active = 0;
    for (size_t i = 0; i < count; ++i) {
        sb_target *target = &targets[i];
        target->ready = frame->random_access || (target->ready && !frame->discontinuity);
        if (target->ready) {
            ++active;
        } else {
            ++target->skipped;
        }
    }

    uint8_t *packet = scratch->packet;
    packet[0] = 0x80;
    put32(packet + 4, frame->timestamp90k);
    size_t used = 0;
    for (size_t i = 0; i < frame->count && active; ++i) {
        const sb_span *part = &frame->spans[i];
        for (size_t pos = 0; pos < part->size && active; ) {
            size_t n = part->size - pos;
            if (n > payload_limit - used) {
                n = payload_limit - used;
            }
            /* Copy each PS byte once, independent of the target count. */
            for (size_t j = 0; j < n; ++j) {
                packet[SB_RTP_HEADER + used + j] = part->data[pos + j];
            }
            pos += n;
            used += n;
            remaining -= n;
            if (used < payload_limit && remaining) {
                continue;
            }
            uint8_t marker = frame->video && !remaining ? 0x80 : 0;
            for (size_t k = 0; k < count; ++k) {
                sb_target *target = &targets[k];
                if (!target->ready) {
                    continue;
                }
                packet[1] = marker | target->payload_type;
                packet[2] = (uint8_t)(target->sequence >> 8);
                packet[3] = (uint8_t)target->sequence;
                put32(packet + 8, target->ssrc);
                /* A rejected packet leaves an observable sequence gap. */
                ++target->sequence;
                if (!target->try_send(target->context, packet, SB_RTP_HEADER + used)) {
                    ++target->congestion;
                    target->ready = false;
                    --active;
                }
            }
            used = 0;
        }
    }
    return true;
}
