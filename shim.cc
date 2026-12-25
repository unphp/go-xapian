/* go-xapian C++ <-> C bridge implementation.
 *
 * Every entry point catches Xapian (and std) exceptions and stores their
 * description in a thread-local buffer; pointer-returning functions yield
 * NULL on failure, and Go retrieves the details via gx_last_error_*.
 */
#include "shim.h"

#include <cstring>
#include <new>
#include <string>
#include <utility>

#include <xapian.h>

namespace {

struct ErrBuf {
    std::string type;
    std::string msg;
};
thread_local ErrBuf g_err;

void set_error(const char *type, const std::string &msg) {
    g_err.type = type ? type : "Error";
    g_err.msg = msg;
}

#define GX_CATCH(ret)                                                     \
    catch (const Xapian::Error &e) {                                      \
        set_error(e.get_type(), e.get_msg());                            \
        return ret;                                                       \
    }                                                                     \
    catch (const std::bad_alloc &) {                                      \
        set_error("BadAlloc", "out of memory");                          \
        return ret;                                                       \
    }                                                                     \
    catch (const std::exception &e) {                                     \
        set_error("StdException", e.what());                             \
        return ret;                                                       \
    }                                                                     \
    catch (...) {                                                         \
        set_error("UnknownException", "unknown C++ exception");          \
        return ret;                                                       \
    }

inline Xapian::Document *heap_doc(Xapian::Document d) {
    return new Xapian::Document(std::move(d));
}

/* WritableDatabase& from a handle known to be writable (creation enforced it). */
inline Xapian::WritableDatabase &writable(void *db) {
    return static_cast<Xapian::WritableDatabase &>(*static_cast<Xapian::Database *>(db));
}
inline bool is_writable_handle(void *db) {
    auto *d = static_cast<Xapian::Database *>(db);
    /* WritableDatabase adds no data members before the base, so a dynamic cast
     * via its vtable type_info is the safe discriminator. */
    return dynamic_cast<Xapian::WritableDatabase *>(d) != nullptr;
}
inline Xapian::Database &dbref(void *db) { return *static_cast<Xapian::Database *>(db); }

} // namespace

extern "C" {

const char *gx_version(void) { return Xapian::version_string(); }

const char *gx_last_error_type(void) { return g_err.type.c_str(); }
const char *gx_last_error_msg(void) { return g_err.msg.c_str(); }

void gx_mem_free(void *p) { std::free(p); }

void *gx_db_open(const char *path, unsigned flags) {
    try {
        return new Xapian::Database(std::string_view(path), static_cast<int>(flags));
    } GX_CATCH(NULL)
}

void *gx_db_open_writable(const char *path, unsigned flags) {
    try {
        return new Xapian::WritableDatabase(std::string_view(path), static_cast<int>(flags));
    } GX_CATCH(NULL)
}

void gx_db_free(void *db) {
    if (!db) return;
    delete static_cast<Xapian::Database *>(db);
}

int gx_db_is_writable(void *db) { return is_writable_handle(db) ? 1 : 0; }

unsigned gx_db_doccount(void *db) {
    try {
        return static_cast<unsigned>(dbref(db).get_doccount());
    } GX_CATCH(0)
}

void *gx_db_get_document(void *db, unsigned docid) {
    try {
        return heap_doc(dbref(db).get_document(static_cast<Xapian::docid>(docid)));
    } GX_CATCH(NULL)
}

int gx_db_commit(void *db) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return -1;
    }
    try {
        writable(db).commit();
        return 0;
    } GX_CATCH(-1)
}

unsigned gx_db_add_document(void *db, void *doc) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return 0;
    }
    try {
        return static_cast<unsigned>(writable(db).add_document(*static_cast<Xapian::Document *>(doc)));
    } GX_CATCH(0)
}

int gx_db_replace_document(void *db, unsigned docid, void *doc) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return -1;
    }
    try {
        writable(db).replace_document(static_cast<Xapian::docid>(docid),
                                      *static_cast<Xapian::Document *>(doc));
        return 0;
    } GX_CATCH(-1)
}

int gx_db_delete_document(void *db, unsigned docid) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return -1;
    }
    try {
        writable(db).delete_document(static_cast<Xapian::docid>(docid));
        return 0;
    } GX_CATCH(-1)
}

int gx_db_delete_document_term(void *db, const char *unique_term) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return -1;
    }
    try {
        writable(db).delete_document(std::string_view(unique_term));
        return 0;
    } GX_CATCH(-1)
}

void *gx_doc_new(void) {
    try {
        return new Xapian::Document();
    } GX_CATCH(NULL)
}

void gx_doc_free(void *doc) {
    if (doc) delete static_cast<Xapian::Document *>(doc);
}

int gx_doc_set_data(void *doc, const char *data, unsigned long len) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        d->set_data(std::string_view(data ? data : "", len));
        return 0;
    } GX_CATCH(-1)
}

int gx_doc_add_term(void *doc, const char *term, unsigned wdf_inc) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        d->add_term(std::string_view(term), static_cast<Xapian::termcount>(wdf_inc));
        return 0;
    } GX_CATCH(-1)
}

int gx_doc_add_boolean_term(void *doc, const char *term) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        d->add_boolean_term(std::string_view(term));
        return 0;
    } GX_CATCH(-1)
}

int gx_doc_add_value(void *doc, unsigned slot, const char *value, unsigned long len) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        d->add_value(static_cast<Xapian::valueno>(slot),
                     std::string_view(value ? value : "", len));
        return 0;
    } GX_CATCH(-1)
}

unsigned gx_doc_get_docid(void *doc) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        return static_cast<unsigned>(d->get_docid());
    } GX_CATCH(0)
}

char *gx_doc_get_data_copy(void *doc, unsigned long *out_len) {
    auto *d = static_cast<Xapian::Document *>(doc);
    try {
        std::string s = d->get_data();
        if (out_len) *out_len = static_cast<unsigned long>(s.size());
        char *buf = static_cast<char *>(std::malloc(s.size() + 1));
        if (!buf) {
            set_error("BadAlloc", "out of memory");
            return NULL;
        }
        std::memcpy(buf, s.data(), s.size());
        buf[s.size()] = '\0';
        return buf;
    } GX_CATCH(NULL)
}

void *gx_qp_new(void) {
    try {
        return new Xapian::QueryParser();
    } GX_CATCH(NULL)
}

void gx_qp_free(void *qp) {
    if (qp) delete static_cast<Xapian::QueryParser *>(qp);
}

int gx_qp_set_database(void *qp, void *db) {
    try {
        static_cast<Xapian::QueryParser *>(qp)->set_database(dbref(db));
        return 0;
    } GX_CATCH(-1)
}

int gx_qp_set_default_op(void *qp, int op) {
    try {
        static_cast<Xapian::QueryParser *>(qp)->set_default_op(static_cast<Xapian::Query::op>(op));
        return 0;
    } GX_CATCH(-1)
}

int gx_qp_add_prefix(void *qp, const char *field, const char *prefix) {
    try {
        static_cast<Xapian::QueryParser *>(qp)->add_prefix(
            std::string_view(field ? field : ""),
            std::string_view(prefix ? prefix : ""));
        return 0;
    } GX_CATCH(-1)
}

int gx_qp_set_stemmer(void *qp, void *stem) {
    try {
        static_cast<Xapian::QueryParser *>(qp)->set_stemmer(*static_cast<Xapian::Stem *>(stem));
        return 0;
    } GX_CATCH(-1)
}

int gx_qp_set_stemming_strategy(void *qp, int strategy) {
    try {
        static_cast<Xapian::QueryParser *>(qp)->set_stemming_strategy(
            static_cast<Xapian::QueryParser::stem_strategy>(strategy));
        return 0;
    } GX_CATCH(-1)
}

void *gx_qp_parse(void *qp, const char *query_string, unsigned flags,
                  const char *default_prefix) {
    try {
        Xapian::Query q = static_cast<Xapian::QueryParser *>(qp)->parse_query(
            std::string_view(query_string ? query_string : ""),
            flags,
            default_prefix ? std::string_view(default_prefix) : std::string_view());
        return new Xapian::Query(std::move(q));
    } GX_CATCH(NULL)
}

void gx_query_free(void *q) {
    if (q) delete static_cast<Xapian::Query *>(q);
}

void *gx_query_combine(int op, void *a, void *b) {
    try {
        return new Xapian::Query(static_cast<Xapian::Query::op>(op),
                                 *static_cast<Xapian::Query *>(a),
                                 *static_cast<Xapian::Query *>(b));
    } GX_CATCH(NULL)
}

void *gx_enq_new(void *db) {
    try {
        return new Xapian::Enquire(dbref(db));
    } GX_CATCH(NULL)
}

void gx_enq_free(void *enq) {
    if (enq) delete static_cast<Xapian::Enquire *>(enq);
}

int gx_enq_set_query(void *enq, void *query) {
    try {
        static_cast<Xapian::Enquire *>(enq)->set_query(*static_cast<Xapian::Query *>(query));
        return 0;
    } GX_CATCH(-1)
}

int gx_enq_set_sort_by_value(void *enq, unsigned slot, int reverse) {
    try {
        static_cast<Xapian::Enquire *>(enq)->set_sort_by_value(
            static_cast<Xapian::valueno>(slot), reverse != 0);
        return 0;
    } GX_CATCH(-1)
}

void *gx_enq_get_mset(void *enq, unsigned first, unsigned maxitems) {
    try {
        Xapian::MSet ms = static_cast<Xapian::Enquire *>(enq)->get_mset(
            static_cast<Xapian::doccount>(first), static_cast<Xapian::doccount>(maxitems));
        return new Xapian::MSet(std::move(ms));
    } GX_CATCH(NULL)
}

void gx_mset_free(void *ms) {
    if (ms) delete static_cast<Xapian::MSet *>(ms);
}

unsigned gx_mset_size(void *ms) {
    try {
        return static_cast<unsigned>(static_cast<Xapian::MSet *>(ms)->size());
    } GX_CATCH(0)
}

unsigned gx_mset_get_matches_estimated(void *ms) {
    try {
        return static_cast<unsigned>(static_cast<Xapian::MSet *>(ms)->get_matches_estimated());
    } GX_CATCH(0)
}

unsigned gx_mset_docid(void *ms, unsigned i) {
    try {
        Xapian::MSet &m = *static_cast<Xapian::MSet *>(ms);
        return static_cast<unsigned>(m[i].get_document().get_docid());
    } GX_CATCH(0)
}
double gx_mset_weight(void *ms, unsigned i) {
    try {
        Xapian::MSet &m = *static_cast<Xapian::MSet *>(ms);
        return m[i].get_weight();
    } GX_CATCH(0.0)
}

void *gx_mset_document_copy(void *ms, unsigned i) {
    try {
        Xapian::MSet &m = *static_cast<Xapian::MSet *>(ms);
        return heap_doc(m[i].get_document());
    } GX_CATCH(NULL)
}

void *gx_stem_new(const char *language) {
    try {
        return new Xapian::Stem(std::string_view(language ? language : ""));
    } GX_CATCH(NULL)
}

void gx_stem_free(void *stem) {
    if (stem) delete static_cast<Xapian::Stem *>(stem);
}

void *gx_tg_new(void) {
    try {
        return new Xapian::TermGenerator();
    } GX_CATCH(NULL)
}

void gx_tg_free(void *tg) {
    if (tg) delete static_cast<Xapian::TermGenerator *>(tg);
}

int gx_tg_set_stemmer(void *tg, void *stem) {
    try {
        static_cast<Xapian::TermGenerator *>(tg)->set_stemmer(*static_cast<Xapian::Stem *>(stem));
        return 0;
    } GX_CATCH(-1)
}

int gx_tg_set_document(void *tg, void *doc) {
    try {
        static_cast<Xapian::TermGenerator *>(tg)->set_document(*static_cast<Xapian::Document *>(doc));
        return 0;
    } GX_CATCH(-1)
}

int gx_tg_index_text(void *tg, const char *text, unsigned long len,
                     unsigned wdf_inc, const char *prefix) {
    try {
        static_cast<Xapian::TermGenerator *>(tg)->index_text(
            std::string_view(text ? text : "", len),
            static_cast<Xapian::termcount>(wdf_inc),
            prefix ? std::string_view(prefix) : std::string_view());
        return 0;
    } GX_CATCH(-1)
}

unsigned gx_db_replace_document_term(void *db, const char *unique_term, void *doc) {
    if (!is_writable_handle(db)) {
        set_error("InvalidOperation", "database handle is not writable");
        return 0;
    }
    try {
        return static_cast<unsigned>(writable(db).replace_document(
            std::string_view(unique_term), *static_cast<Xapian::Document *>(doc)));
    } GX_CATCH(0)
}

char *gx_sortable_serialise_copy(double value, unsigned long *out_len) {
    try {
        std::string s = Xapian::sortable_serialise(value);
        if (out_len) *out_len = static_cast<unsigned long>(s.size());
        char *buf = static_cast<char *>(std::malloc(s.size() + 1));
        if (!buf) {
            set_error("BadAlloc", "out of memory");
            return NULL;
        }
        std::memcpy(buf, s.data(), s.size());
        buf[s.size()] = '\0';
        return buf;
    } GX_CATCH(NULL)
}

double gx_sortable_unserialise(const char *data, unsigned long len) {
    try {
        return Xapian::sortable_unserialise(std::string_view(data ? data : "", len));
    } GX_CATCH(0.0)
}

unsigned gx_doc_values_count(void *doc) {
    try {
        return static_cast<unsigned>(static_cast<Xapian::Document *>(doc)->values_count());
    } GX_CATCH(0)
}

char *gx_doc_get_value_copy(void *doc, unsigned slot, unsigned long *out_len) {
    try {
        std::string s = static_cast<Xapian::Document *>(doc)->get_value(static_cast<Xapian::valueno>(slot));
        if (out_len) *out_len = static_cast<unsigned long>(s.size());
        char *buf = static_cast<char *>(std::malloc(s.size() + 1));
        if (!buf) {
            set_error("BadAlloc", "out of memory");
            return NULL;
        }
        std::memcpy(buf, s.data(), s.size());
        buf[s.size()] = '\0';
        return buf;
    } GX_CATCH(NULL)
}

} /* extern "C" */
