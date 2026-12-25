/* go-xapian C++ <-> C bridge header.
 *
 * Xapian (like most C++ libraries) exposes no flat C API, and cgo cannot call
 * C++ directly (name mangling, exceptions, templates).  Every function below
 * is a tiny extern "C" wrapper implemented in shim.cc that converts Xapian
 * C++ exceptions into a thread-local error message retrievable via
 * gx_last_error_type()/gx_last_error_msg().
 *
 * Ownership conventions:
 *  - Every `void*` handle returned by a `gx_*_new/open/parse/get_mset/...`
 *    function must be released with the matching `gx_*_free` (or reached via
 *    runtime.SetFinalizer on the Go side).
 *  - char* results are malloc'd and must be released with gx_mem_free().
 */
#ifndef GO_XAPIAN_SHIM_H
#define GO_XAPIAN_SHIM_H

#ifdef __cplusplus
extern "C" {
#endif

/* Library version string, e.g. "2.2.1". Never NULL. */
const char *gx_version(void);

/* Thread-local error state of the most recent failed call on this thread.
 * Valid until the next gx_* call on the same OS thread. */
const char *gx_last_error_type(void);
const char *gx_last_error_msg(void);
void gx_mem_free(void *p);

/* --- Database ------------------------------------------------------- */
/* flags follow Xapian constants.h: DB_CREATE_OR_OPEN=0, DB_CREATE_OR_OVERWRITE=1,
 * DB_CREATE=2, DB_OPEN=3 (plus bit flags like DB_NO_SYNC=4).
 * gx_db_open returns a read-only handle; gx_db_open_writable a writable one. */
void *gx_db_open(const char *path, unsigned flags);
void *gx_db_open_writable(const char *path, unsigned flags);
void gx_db_free(void *db);
int gx_db_is_writable(void *db);
unsigned gx_db_doccount(void *db);
/* Document by id (readable on both handle kinds). Returns NULL on error. */
void *gx_db_get_document(void *db, unsigned docid);
/* Writable-only operations; they set an error if the handle is read-only. */
int gx_db_commit(void *db);
unsigned gx_db_add_document(void *db, void *doc);   /* returns new docid, 0 on error */
int gx_db_replace_document(void *db, unsigned docid, void *doc);
int gx_db_delete_document(void *db, unsigned docid);
int gx_db_delete_document_term(void *db, const char *unique_term);

/* --- Document -------------------------------------------------------- */
void *gx_doc_new(void);
void gx_doc_free(void *doc);
int gx_doc_set_data(void *doc, const char *data, unsigned long len);
int gx_doc_add_term(void *doc, const char *term, unsigned wdf_inc);
int gx_doc_add_boolean_term(void *doc, const char *term);
/* Xapian 2.x stores every value slot as an opaque string. */
int gx_doc_add_value(void *doc, unsigned slot, const char *value, unsigned long len);
unsigned gx_doc_get_docid(void *doc);                /* 0 when not from a db / error */
/* malloc'd copy of the document data; *out_len receives its length.
 * NULL is returned only on allocation failure (data itself may be empty). */
char *gx_doc_get_data_copy(void *doc, unsigned long *out_len);

unsigned gx_doc_values_count(void *doc);                 /* Xapian::Document::values_count() */
/* Heap copy of the value bytes stored in slot ('' when unset — get_value does
 * not throw).  Free with gx_mem_free(). NULL only on internal failure. */
char *gx_doc_get_value_copy(void *doc, unsigned slot, unsigned long *out_len);

/* --- Query / QueryParser --------------------------------------------- */
void *gx_qp_new(void);
void gx_qp_free(void *qp);
int gx_qp_set_database(void *qp, void *db);
int gx_qp_set_default_op(void *qp, int op);          /* Xapian::Query::op value */
/* default_prefix may be NULL. Returns a heap Query or NULL on error. */
void *gx_qp_parse(void *qp, const char *query_string, unsigned flags,
                  const char *default_prefix);
void gx_query_free(void *q);

/* Combine two heap Query objects with Xapian::Query::op (e.g. OP_AND=0,
 * OP_OR=1, OP_AND_NOT=2).  Returns a new heap Query; inputs are untouched. */
void *gx_query_combine(int op, void *a, void *b);

/* Registers a field prefix so that "field:word" query strings map onto
 * terms indexed with the same prefix via TermGenerator. */
int gx_qp_add_prefix(void *qp, const char *field, const char *prefix);

/* Query-side stemming (mirrors the PHP SWIG XapianQueryParser usage).
 * strategy: Xapian::QueryParser::stem_strategy (STEM_SOME=1). */
int gx_qp_set_stemmer(void *qp, void *stem);
int gx_qp_set_stemming_strategy(void *qp, int strategy);

/* --- Enquire / MSet --------------------------------------------------- */
void *gx_enq_new(void *db);
void gx_enq_free(void *enq);
int gx_enq_set_query(void *enq, void *query);
int gx_enq_set_sort_by_value(void *enq, unsigned slot, int reverse);
/* Returns a heap MSet (at most maxitems results starting at first). */
void *gx_enq_get_mset(void *enq, unsigned first, unsigned maxitems);
void gx_mset_free(void *ms);
unsigned gx_mset_size(void *ms);
/* Estimated total matches (Xapian::MSet::get_matches_estimated()) — this is
 * what the PHP code used for both count() and total_num, NOT size(). */
unsigned gx_mset_get_matches_estimated(void *ms);
unsigned gx_mset_docid(void *ms, unsigned i);        /* 0 on error / invalid slot */
double gx_mset_weight(void *ms, unsigned i);
/* Heap Document copy of the i-th result (owns its data/terms/values). */
void *gx_mset_document_copy(void *ms, unsigned i);

/* --- Stem / TermGenerator (index-time tokenization & stemming) ------- */
void *gx_stem_new(const char *language);          /* e.g. "english" */
void gx_stem_free(void *stem);
void *gx_tg_new(void);
void gx_tg_free(void *tg);
int gx_tg_set_stemmer(void *tg, void *stem);
int gx_tg_set_document(void *tg, void *doc);      /* indexed terms land here */
/* prefix may be NULL (no prefix). Returns 0 on success. */
int gx_tg_index_text(void *tg, const char *text, unsigned long len,
                     unsigned wdf_inc, const char *prefix);

/* --- Unique-term document replacement (upsert) ------------------------ */
/* Replaces the document carrying unique_term, or adds a new one when no
 * document has that term yet.  Returns the docid used (>0), 0 on error. */
unsigned gx_db_replace_document_term(void *db, const char *unique_term, void *doc);

/* --- Sortable value codecs (Xapian::sortable_serialise family) --------- */
/* malloc'd serialised bytes + length; free with gx_mem_free(). */
char *gx_sortable_serialise_copy(double value, unsigned long *out_len);
double gx_sortable_unserialise(const char *data, unsigned long len);

#ifdef __cplusplus
} /* extern "C" */
#endif

#endif /* GO_XAPIAN_SHIM_H */
