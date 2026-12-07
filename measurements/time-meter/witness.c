#define _GNU_SOURCE
#include <arpa/inet.h>
#include <err.h>
#include <errno.h>
#include <fcntl.h>
#include <inttypes.h>
#include <linux/genetlink.h>
#include <net/if.h>
#include <sched.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/time.h>
#include <time.h>
#include <unistd.h>

enum {
    ADD_PDR = 1, ADD_URR = 10, DEL_URR = 12, GET_REPORT = 17, GET_MULTI_REPORTS = 19,
    LINK = 1,
    PDR_ID = 3, PDR_PRECEDENCE = 4, PDR_PDI = 5, PDR_HEADER_REMOVAL = 6,
    PDR_FAR_ID = 7, PDR_BUFFER_PATH = 9, PDR_SEID = 11, PDR_URR_ID = 12,
    PDI_UE_ADDR = 1, PDI_F_TEID = 2, PDI_SRC_INTF = 4,
    F_TEID_ID = 1, F_TEID_ADDR = 2,
    SRC_ACCESS = 0, SRC_CORE = 1,
    URR_ID = 3, URR_METHOD = 4, URR_TRIGGER = 5, URR_PERIOD = 6, URR_INFO = 7, URR_SEID = 8,
    URR_MULTI = 11, URR_COUNT = 12,
    DURAT = 1, VOLUM = 2, PERIO = 1, ISTM = 8, MNOP = 16,
    UR = 5, UR_ID = 3, UR_VOLUME = 6, UR_SEID = 10, UR_DURATION = 11,
    VOL_DL_BYTES = 4, VOL_DL_PACKETS = 7,
    DL_URR = 101, UL_URR = 102, VOLUME_URR = 103, IMMEDIATE_URR = 104,
    EXTRA_URR = 200, EXTRA_COUNT = 48,
    PORT = 5301,
};

static const uint64_t seid = 1;
static const char core_addr[] = "60.60.1.10";
static const char dl_addr[] = "60.60.0.10";
static const char ul_addr[] = "60.60.0.20";

struct message {
    struct nlmsghdr nl;
    struct genlmsghdr genl;
    unsigned char attrs[8192];
};

struct client {
    int fd;
    uint16_t family;
    uint32_t seq;
    uint32_t ifindex;
};

struct report {
    bool has_duration;
    uint32_t seconds;
    const struct nlattr *volume;
};

static struct message request(uint16_t family, uint8_t cmd, uint16_t flags)
{
    return (struct message){
        .nl = { .nlmsg_len = NLMSG_LENGTH(GENL_HDRLEN), .nlmsg_type = family,
                .nlmsg_flags = NLM_F_REQUEST | flags },
        .genl = { .cmd = cmd },
    };
}

static struct nlattr *put(struct message *m, uint16_t type, size_t size, const void *data)
{
    size_t len = NLA_HDRLEN + size;
    if (m->nl.nlmsg_len + NLA_ALIGN(len) > sizeof(*m))
        errx(1, "netlink request too large");
    struct nlattr *a = (void *)((unsigned char *)m + m->nl.nlmsg_len);
    a->nla_type = type;
    a->nla_len = len;
    if (size)
        memcpy((unsigned char *)a + NLA_HDRLEN, data, size);
    m->nl.nlmsg_len += NLA_ALIGN(len);
    return a;
}

#define U8(m, type, val) put((m), (type), sizeof(uint8_t), &(uint8_t){ (val) })
#define U32(m, type, val) put((m), (type), sizeof(uint32_t), &(uint32_t){ (val) })
#define U64(m, type, val) put((m), (type), sizeof(uint64_t), &(uint64_t){ (val) })

static void finish_nest(struct message *m, struct nlattr *a)
{
    a->nla_len = (unsigned char *)m + m->nl.nlmsg_len - (unsigned char *)a;
}

static const void *payload(const struct nlattr *a)
{
    return (const unsigned char *)a + NLA_HDRLEN;
}

static const struct nlattr *attr(const void *data, size_t size, uint16_t type)
{
    const struct nlattr *found = NULL;
    while (size) {
        const struct nlattr *a = data;
        if (size < (size_t)NLA_HDRLEN || a->nla_len < NLA_HDRLEN ||
            (size_t)NLA_ALIGN(a->nla_len) > size)
            errx(1, "malformed netlink attributes");
        if ((a->nla_type & NLA_TYPE_MASK) == type) {
            if (found)
                errx(1, "duplicate netlink attribute %u", type);
            found = a;
        }
        size -= NLA_ALIGN(a->nla_len);
        data = (const unsigned char *)data + NLA_ALIGN(a->nla_len);
    }
    return found;
}

static const struct nlattr *child(const struct nlattr *nest, uint16_t type)
{
    if (!nest || !(nest->nla_type & NLA_F_NESTED))
        errx(1, "missing nested netlink attributes");
    return attr(payload(nest), nest->nla_len - NLA_HDRLEN, type);
}

static void native(const struct nlattr *a, uint16_t type, void *out, size_t size)
{
    if (!a || a->nla_type != type || a->nla_len != NLA_HDRLEN + size)
        errx(1, "expected native %zu-bit netlink attribute %u", size * 8, type);
    memcpy(out, payload(a), size);
}

static uint64_t read_u64(const struct nlattr *nest, uint16_t type)
{
    uint64_t n;
    native(child(nest, type), type, &n, sizeof(n));
    return n;
}

static const struct nlattr *top(const struct message *m, uint16_t type)
{
    return attr(m->attrs, m->nl.nlmsg_len - NLMSG_LENGTH(GENL_HDRLEN), type);
}

static void exchange(struct client *c, struct message *req, struct message *reply, int expected_errno)
{
    struct message ack;
    struct message *resp = reply ? reply : &ack;
    req->nl.nlmsg_seq = ++c->seq;
    if (!reply)
        req->nl.nlmsg_flags |= NLM_F_ACK;
    if (send(c->fd, req, req->nl.nlmsg_len, 0) != (ssize_t)req->nl.nlmsg_len)
        err(1, "send netlink command %u", req->genl.cmd);
    ssize_t n = recv(c->fd, resp, sizeof(*resp), MSG_TRUNC);
    if (n < 0)
        err(1, "receive netlink command %u", req->genl.cmd);
    if ((size_t)n > sizeof(*resp) || n < NLMSG_HDRLEN ||
        resp->nl.nlmsg_len != (size_t)n || resp->nl.nlmsg_seq != c->seq)
        errx(1, "invalid netlink reply for command %u", req->genl.cmd);
    if (resp->nl.nlmsg_type == NLMSG_ERROR && (size_t)n >= NLMSG_LENGTH(sizeof(int))) {
        int status;
        memcpy(&status, (unsigned char *)resp + NLMSG_HDRLEN, sizeof(status));
        if (status) {
            if (status == -expected_errno)
                return;
            errno = -status;
            err(1, "netlink command %u", req->genl.cmd);
        }
        if (expected_errno)
            errx(1, "command %u accepted a rejected operation", req->genl.cmd);
        if (!reply)
            return;
    }
    if (!reply || resp->nl.nlmsg_type != req->nl.nlmsg_type || (size_t)n < NLMSG_LENGTH(GENL_HDRLEN))
        errx(1, "unexpected netlink reply for command %u", req->genl.cmd);
}

static void set_receive_timeout(int fd)
{
    const struct timeval timeout = { .tv_sec = 3 };
    if (setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof(timeout)) < 0)
        err(1, "setsockopt SO_RCVTIMEO");
}

static struct client connect_gtp5g(void)
{
    struct client c = {
        .fd = socket(AF_NETLINK, SOCK_RAW | SOCK_CLOEXEC, NETLINK_GENERIC),
        .ifindex = if_nametoindex("upf"),
    };
    struct sockaddr_nl kernel = { .nl_family = AF_NETLINK };
    if (c.fd < 0 || connect(c.fd, (const struct sockaddr *)&kernel, sizeof(kernel)) < 0)
        err(1, "connect to generic netlink");
    if (!c.ifindex)
        err(1, "find upf interface");
    set_receive_timeout(c.fd);
    struct message req = request(GENL_ID_CTRL, CTRL_CMD_GETFAMILY, 0), reply;
    req.genl.version = 1;
    put(&req, CTRL_ATTR_FAMILY_NAME, sizeof("gtp5g"), "gtp5g");
    exchange(&c, &req, &reply, 0);
    native(top(&reply, CTRL_ATTR_FAMILY_ID), CTRL_ATTR_FAMILY_ID, &c.family, sizeof(c.family));
    return c;
}

static struct message urr_request(const struct client *c, uint8_t cmd, uint32_t id)
{
    struct message req = request(c->family, cmd, cmd == ADD_URR ? NLM_F_EXCL : 0);
    U32(&req, LINK, c->ifindex);
    U32(&req, URR_ID, id);
    U64(&req, URR_SEID, seid);
    return req;
}

static void add_urr(struct client *c, uint32_t id, uint8_t method, uint8_t info)
{
    struct message req = urr_request(c, ADD_URR, id);
    U8(&req, URR_METHOD, method);
    if (info)
        U8(&req, URR_INFO, info);
    if (method == VOLUM) {
        U32(&req, URR_TRIGGER, PERIO);
        U32(&req, URR_PERIOD, 60);
    }
    exchange(c, &req, NULL, 0);
}

static struct in_addr ipv4(const char *text)
{
    struct in_addr addr;
    if (inet_pton(AF_INET, text, &addr) != 1)
        errx(1, "invalid IPv4 address %s", text);
    return addr;
}

static void add_pdr(struct client *c, bool uplink)
{
    uint32_t far = uplink ? 1 : 2;
    struct message req = request(c->family, ADD_PDR, NLM_F_EXCL);
    U32(&req, LINK, c->ifindex);
    U32(&req, PDR_ID, far);
    U32(&req, PDR_PRECEDENCE, far);
    U64(&req, PDR_SEID, seid);
    U32(&req, PDR_FAR_ID, far);
    put(&req, PDR_BUFFER_PATH, sizeof("/"), "/");
    U32(&req, PDR_URR_ID, uplink ? UL_URR : DL_URR);
    if (uplink)
        U8(&req, PDR_HEADER_REMOVAL, 0);
    else
        U32(&req, PDR_URR_ID, VOLUME_URR);
    struct nlattr *pdi = put(&req, PDR_PDI | NLA_F_NESTED, 0, NULL);
    U32(&req, PDI_UE_ADDR, ipv4(uplink ? ul_addr : dl_addr).s_addr);
    U8(&req, PDI_SRC_INTF, uplink ? SRC_ACCESS : SRC_CORE);
    if (uplink) {
        struct nlattr *fteid = put(&req, PDI_F_TEID | NLA_F_NESTED, 0, NULL);
        U32(&req, F_TEID_ID, 79);
        U32(&req, F_TEID_ADDR, ipv4("10.200.0.1").s_addr);
        finish_nest(&req, fteid);
    }
    finish_nest(&req, pdi);
    exchange(c, &req, NULL, 0);
}

static struct report parse_report(const struct nlattr *ur, uint32_t id)
{
    uint32_t actual;
    native(child(ur, UR_ID), UR_ID, &actual, sizeof(actual));
    if (actual != id || read_u64(ur, UR_SEID) != seid)
        errx(1, "wrong report identity for URR %u", id);
    const struct nlattr *duration = child(ur, UR_DURATION);
    struct report report = { .has_duration = duration != NULL, .volume = child(ur, UR_VOLUME) };
    if (duration)
        native(duration, UR_DURATION, &report.seconds, sizeof(report.seconds));
    return report;
}

static struct report read_report(struct client *c, uint8_t cmd, uint32_t id, struct message *reply)
{
    struct message req = urr_request(c, cmd, id);
    exchange(c, &req, reply, 0);
    return parse_report(top(reply, UR), id);
}

static void expect_duration(struct client *c, const char *step, uint8_t cmd,
                            uint32_t id, uint32_t min, uint32_t max)
{
    struct message reply;
    struct report r = read_report(c, cmd, id, &reply);
    if (!r.has_duration)
        errx(1, "%s missing duration attribute %u", step, UR_DURATION);
    if (r.seconds < min || r.seconds > max)
        errx(1, "%s duration=%" PRIu32 " expected=%" PRIu32 "..%" PRIu32,
             step, r.seconds, min, max);
    printf("TIME_METER_%s duration=%" PRIu32 "\n", step, r.seconds);
}

static void expect_unrelated_and_legacy(struct client *c)
{
    uint32_t ids[2 + EXTRA_COUNT] = { UL_URR, VOLUME_URR };
    for (uint32_t i = 0; i < EXTRA_COUNT; i++) {
        ids[2 + i] = EXTRA_URR + i;
        add_urr(c, ids[2 + i], VOLUM, 0);
    }
    struct message req = request(c->family, GET_MULTI_REPORTS, 0), reply;
    U32(&req, LINK, c->ifindex);
    U32(&req, URR_COUNT, sizeof(ids) / sizeof(ids[0]));
    for (size_t i = 0; i < sizeof(ids) / sizeof(ids[0]); i++) {
        struct nlattr *entry = put(&req, URR_MULTI | NLA_F_NESTED, 0, NULL);
        U32(&req, URR_ID, ids[i]);
        U64(&req, URR_SEID, seid);
        finish_nest(&req, entry);
    }
    exchange(c, &req, &reply, 0);
    const unsigned char *next = reply.attrs;
    size_t remaining = reply.nl.nlmsg_len - NLMSG_LENGTH(GENL_HDRLEN);
    for (size_t i = 0; i < sizeof(ids) / sizeof(ids[0]); i++) {
        const struct nlattr *entry = (const struct nlattr *)next;
        if (remaining < (size_t)NLA_HDRLEN || entry->nla_len < NLA_HDRLEN ||
            (size_t)NLA_ALIGN(entry->nla_len) > remaining ||
            (entry->nla_type & NLA_TYPE_MASK) != UR)
            errx(1, "missing or malformed batch report %zu", i);
        struct report r = parse_report(entry, ids[i]);
        if (i == 0 && (!r.has_duration || r.seconds != 0))
            errx(1, "unrelated URR must remain dormant in a batch query");
        if (i != 0 && r.has_duration)
            errx(1, "unexpected duration in legacy report");
        if (i == 1 && (read_u64(r.volume, VOL_DL_PACKETS) != 1 ||
                      read_u64(r.volume, VOL_DL_BYTES) == 0))
            errx(1, "legacy report must contain one DL packet");
        next += NLA_ALIGN(entry->nla_len);
        remaining -= NLA_ALIGN(entry->nla_len);
    }
    if (remaining)
        errx(1, "extra batch reports");
    puts("TIME_METER_UNRELATED duration=0");
    puts("TIME_METER_LEGACY dl_packets=1 duration=absent");
    printf("TIME_METER_BATCH count=%zu\n", sizeof(ids) / sizeof(ids[0]));
}

static struct sockaddr_in endpoint(const char *addr)
{
    return (struct sockaddr_in){ .sin_family = AF_INET, .sin_port = htons(PORT), .sin_addr = ipv4(addr) };
}

static int udp_socket(const char *local)
{
    int fd = socket(AF_INET, SOCK_DGRAM | SOCK_CLOEXEC, 0);
    struct sockaddr_in addr = endpoint(local);
    if (fd < 0 || bind(fd, (const struct sockaddr *)&addr, sizeof(addr)) < 0)
        err(1, "bind UDP socket on %s", local);
    set_receive_timeout(fd);
    return fd;
}

static void packet(int tx, const char *dst, int rx, char mark)
{
    struct sockaddr_in addr = endpoint(dst);
    if (sendto(tx, &mark, sizeof(mark), 0, (const struct sockaddr *)&addr, sizeof(addr)) != (ssize_t)sizeof(mark))
        err(1, "send packet to %s", dst);
    char buf[2];
    ssize_t n = recv(rx, buf, sizeof(buf), 0);
    if (n < 0)
        err(1, "receive tunneled packet on %s", dst);
    if ((size_t)n != sizeof(mark) || buf[0] != mark)
        errx(1, "unexpected UDP datagram on %s", dst);
    printf("TIME_METER_PACKET_%c delivered\n", mark);
}

static void wait_ms(long ms)
{
    struct timespec t = { .tv_sec = ms / 1000, .tv_nsec = ms % 1000 * 1000000 };
    int rc;
    while ((rc = clock_nanosleep(CLOCK_MONOTONIC, 0, &t, &t)) == EINTR)
        ;
    if (rc) {
        errno = rc;
        err(1, "sleep");
    }
}

int main(void)
{
    if (getppid() != 1)
        errx(2, "run from the PID 1 guest init");
    setvbuf(stdout, NULL, _IONBF, 0);

    int core_ns = open("/proc/self/ns/net", O_RDONLY | O_CLOEXEC);
    int ran_ns = open("/run/netns/ran", O_RDONLY | O_CLOEXEC);
    if (core_ns < 0 || ran_ns < 0 || setns(ran_ns, CLONE_NEWNET) < 0)
        err(1, "enter RAN network namespace");
    int dl = udp_socket(dl_addr), ul = udp_socket(ul_addr);
    if (setns(core_ns, CLONE_NEWNET) < 0)
        err(1, "return to core network namespace");
    close(ran_ns);
    close(core_ns);
    int core = udp_socket(core_addr);

    struct client c = connect_gtp5g();
    add_urr(&c, DL_URR, DURAT, 0);
    add_urr(&c, UL_URR, DURAT, 0);
    add_urr(&c, VOLUME_URR, VOLUM, MNOP);
    add_urr(&c, IMMEDIATE_URR, DURAT, ISTM);
    add_pdr(&c, false);
    add_pdr(&c, true);
    wait_ms(4000);
    expect_duration(&c, "DORMANT", GET_REPORT, DL_URR, 0, 0);
    expect_duration(&c, "IMMEDIATE", GET_REPORT, IMMEDIATE_URR, 4, 5);
    wait_ms(2500);

    packet(core, dl_addr, dl, 'D');
    wait_ms(2150);
    expect_duration(&c, "DL_QUERY", GET_REPORT, DL_URR, 2, 3);
    struct message change = urr_request(&c, ADD_URR, DL_URR);
    change.nl.nlmsg_flags = NLM_F_REQUEST | NLM_F_REPLACE;
    U8(&change, URR_METHOD, VOLUM);
    exchange(&c, &change, NULL, EOPNOTSUPP);
    puts("TIME_METER_METHOD_CHANGE rejected");
    expect_unrelated_and_legacy(&c);
    wait_ms(3150);
    expect_duration(&c, "DL_DELETE", DEL_URR, DL_URR, 3, 4);

    packet(ul, core_addr, core, 'U');
    wait_ms(2150);
    expect_duration(&c, "UL_QUERY", GET_REPORT, UL_URR, 2, 3);
    return 0;
}
