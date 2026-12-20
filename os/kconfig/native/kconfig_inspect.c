//go:build ignore

/*
 * kconfig_inspect.c - Native Buildroot and Linux Kconfig JSON introspector.
 *
 * Compiles against either Buildroot's support/kconfig objects (-DBUILDROOT_KCONFIG)
 * or Linux's scripts/kconfig objects (-DLINUX_KCONFIG) inside an isolated scratch
 * build directory without modifying read-only source trees.
 *
 * Usage:
 *   kconfig_inspect <kconfig-root-file> <config-file> [--write-config <out-path>]
 */

#include <ctype.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "lkc.h"
#ifdef HAVE_KCONFIG_INTERNAL_H
#include "internal.h"
#endif

#ifdef HAVE_MENU_FILENAME
#define KCONFIG_MENU_FILENAME(m) ((m)->filename ? (m)->filename : "")
#define KCONFIG_PROP_FILENAME(p) ((p)->filename ? (p)->filename : "")
#else
#define KCONFIG_MENU_FILENAME(m) (((m)->file && (m)->file->name) ? (m)->file->name : "")
#define KCONFIG_PROP_FILENAME(p) (((p)->file && (p)->file->name) ? (p)->file->name : "")
#endif

#if defined(HAVE_SYM_IS_CHANGEABLE) || defined(LINUX_KCONFIG)
#define KCONFIG_SYM_CHANGEABLE(s) sym_is_changeable(s)
#else
#define KCONFIG_SYM_CHANGEABLE(s) sym_is_changable(s)
#endif

#if defined(LINUX_KCONFIG) || defined(HAVE_KCONFIG_IMPLY)
#define KCONFIG_HAS_IMPLY 1
#else
#define KCONFIG_HAS_IMPLY 0
#endif

#ifdef KCONFIG_FOR_ALL_SYMBOLS_1ARG
#define FOR_EACH_SYMBOL(idx, sym) for_all_symbols(sym)
#else
#define FOR_EACH_SYMBOL(idx, sym) for_all_symbols(idx, sym)
#endif

struct strbuf {
	char *data;
	size_t len;
	size_t cap;
};

static void sb_init(struct strbuf *sb)
{
	sb->data = NULL;
	sb->len = 0;
	sb->cap = 0;
}

static void sb_free(struct strbuf *sb)
{
	free(sb->data);
	sb->data = NULL;
	sb->len = 0;
	sb->cap = 0;
}

static void sb_append(struct strbuf *sb, const char *s)
{
	size_t n;
	size_t need;
	char *next;

	if (!s || !s[0])
		return;
	n = strlen(s);
	need = sb->len + n + 1;
	if (need > sb->cap) {
		size_t new_cap = sb->cap ? sb->cap * 2 : 128;
		while (new_cap < need)
			new_cap *= 2;
		next = realloc(sb->data, new_cap);
		if (!next)
			return;
		sb->data = next;
		sb->cap = new_cap;
	}
	memcpy(sb->data + sb->len, s, n);
	sb->len += n;
	sb->data[sb->len] = '\0';
}

static void expr_print_cb(void *data, struct symbol *sym, const char *str)
{
	struct strbuf *sb = (struct strbuf *)data;

	(void)sym;
	sb_append(sb, str);
}

static void print_json_string(const char *s)
{
	const unsigned char *p;

	putchar('"');
	if (s) {
		for (p = (const unsigned char *)s; *p; p++) {
			switch (*p) {
			case '"':
				fputs("\\\"", stdout);
				break;
			case '\\':
				fputs("\\\\", stdout);
				break;
			case '\b':
				fputs("\\b", stdout);
				break;
			case '\f':
				fputs("\\f", stdout);
				break;
			case '\n':
				fputs("\\n", stdout);
				break;
			case '\r':
				fputs("\\r", stdout);
				break;
			case '\t':
				fputs("\\t", stdout);
				break;
			default:
				if (*p < 0x20)
					printf("\\u%04x", (unsigned int)*p);
				else
					putchar(*p);
				break;
			}
		}
	}
	putchar('"');
}

static void print_expr_json(struct expr *e)
{
	struct strbuf sb;

	if (!e) {
		fputs("\"\"", stdout);
		return;
	}
	sb_init(&sb);
	expr_print(e, expr_print_cb, &sb, E_NONE);
	print_json_string(sb.data ? sb.data : "");
	sb_free(&sb);
}

static const char *sym_type_string(struct symbol *sym)
{
	if (!sym)
		return "unknown";
	if (sym_is_choice(sym))
		return "choice";
	switch (sym_get_type(sym)) {
	case S_BOOLEAN:
		return "bool";
	case S_TRISTATE:
		return "tristate";
	case S_STRING:
		return "string";
	case S_INT:
		return "int";
	case S_HEX:
		return "hex";
	default:
		return "unknown";
	}
}

static const char *sym_first_prompt(struct symbol *sym)
{
	struct property *prop;

	if (!sym)
		return "";
	for (prop = sym->prop; prop; prop = prop->next) {
		if (prop->type == P_PROMPT && prop->text)
			return prop->text;
	}
	return "";
}

struct menu_node_rec {
	int id;
	int parent_id;
	int choice_group_id;
	struct menu *menu;
	const char **path;
	size_t path_len;
	int *child_ids;
	size_t child_len;
	size_t child_cap;
};

struct menu_table {
	struct menu_node_rec *items;
	size_t len;
	size_t cap;
};

static void mt_init(struct menu_table *mt)
{
	mt->items = NULL;
	mt->len = 0;
	mt->cap = 0;
}

static int mt_add(struct menu_table *mt, struct menu *m, int parent_id, int choice_group_id,
		  const char **parent_path, size_t parent_path_len)
{
	struct menu_node_rec *rec;
	const char *title;
	size_t new_len;

	if (mt->len == mt->cap) {
		size_t new_cap = mt->cap ? mt->cap * 2 : 256;
		struct menu_node_rec *next = realloc(mt->items, new_cap * sizeof(*next));
		if (!next)
			return -1;
		mt->items = next;
		mt->cap = new_cap;
	}

	rec = &mt->items[mt->len];
	memset(rec, 0, sizeof(*rec));
	rec->id = (int)mt->len;
	rec->parent_id = parent_id;
	rec->choice_group_id = choice_group_id;
	rec->menu = m;

	title = menu_get_prompt(m);
	new_len = parent_path_len + (title && title[0] ? 1 : 0);
	if (new_len > 0) {
		rec->path = malloc(new_len * sizeof(const char *));
		if (rec->path) {
			if (parent_path_len > 0)
				memcpy(rec->path, parent_path, parent_path_len * sizeof(const char *));
			if (title && title[0])
				rec->path[parent_path_len] = title;
			rec->path_len = new_len;
		}
	}

	mt->len++;

	if (parent_id >= 0) {
		struct menu_node_rec *parent = &mt->items[parent_id];
		if (parent->child_len == parent->child_cap) {
			size_t next_cap = parent->child_cap ? parent->child_cap * 2 : 8;
			int *next_ids = realloc(parent->child_ids, next_cap * sizeof(int));
			if (next_ids) {
				parent->child_ids = next_ids;
				parent->child_cap = next_cap;
			}
		}
		if (parent->child_len < parent->child_cap)
			parent->child_ids[parent->child_len++] = rec->id;
	}

	return rec->id;
}

static void walk_menu(struct menu_table *mt, struct menu *m, int parent_id, int choice_group_id,
		      const char **parent_path, size_t parent_path_len)
{
	struct menu *child;

	for (; m; m = m->next) {
		int cur_id = mt_add(mt, m, parent_id, choice_group_id, parent_path, parent_path_len);
		if (cur_id < 0)
			continue;
		int child_choice = choice_group_id;
		if (m->sym && sym_is_choice(m->sym))
			child_choice = cur_id;
		else if (m->sym)
			child_choice = -1;
		const char **cur_path = mt->items[cur_id].path;
		size_t cur_path_len = mt->items[cur_id].path_len;
		child = m->list;
		if (child)
			walk_menu(mt, child, cur_id, child_choice, cur_path, cur_path_len);
	}
}

struct sym_list {
	struct symbol **items;
	size_t len;
	size_t cap;
};

static void sl_add_unique(struct sym_list *sl, struct symbol *sym)
{
	size_t i;

	if (!sym || !sym->name || !sym->name[0])
		return;
	for (i = 0; i < sl->len; i++) {
		if (sl->items[i] == sym)
			return;
	}
	if (sl->len == sl->cap) {
		size_t next_cap = sl->cap ? sl->cap * 2 : 16;
		struct symbol **next = realloc(sl->items, next_cap * sizeof(*next));
		if (!next)
			return;
		sl->items = next;
		sl->cap = next_cap;
	}
	sl->items[sl->len++] = sym;
}

static void collect_expr_syms(struct expr *e, struct sym_list *sl)
{
	if (!e)
		return;
	switch (e->type) {
	case E_SYMBOL:
		sl_add_unique(sl, e->left.sym);
		break;
	case E_NOT:
		collect_expr_syms(e->left.expr, sl);
		break;
	case E_OR:
	case E_AND:
#ifdef HAVE_EXPR_E_LIST
	case E_LIST:
#endif
		collect_expr_syms(e->left.expr, sl);
		collect_expr_syms(e->right.expr, sl);
		break;
	case E_EQUAL:
	case E_UNEQUAL:
	case E_LTH:
	case E_LEQ:
	case E_GTH:
	case E_GEQ:
	case E_RANGE:
		sl_add_unique(sl, e->left.sym);
		sl_add_unique(sl, e->right.sym);
		break;
	default:
		break;
	}
}

static struct menu_node_rec *find_menu_for_sym(struct menu_table *mt, struct symbol *sym)
{
	size_t i;
	struct menu_node_rec *prompt_match = NULL;
	struct menu_node_rec *choice_match = NULL;
	struct menu_node_rec *fallback = NULL;

	for (i = 0; i < mt->len; i++) {
		if (mt->items[i].menu && mt->items[i].menu->sym == sym) {
			if (mt->items[i].menu->prompt) {
				if (mt->items[i].choice_group_id >= 0)
					return &mt->items[i];
				if (!prompt_match)
					prompt_match = &mt->items[i];
			}
			if (mt->items[i].choice_group_id >= 0 && !choice_match)
				choice_match = &mt->items[i];
			if (!fallback)
				fallback = &mt->items[i];
		}
	}
	if (prompt_match)
		return prompt_match;
	return choice_match ? choice_match : fallback;
}

static void emit_menus(struct menu_table *mt)
{
	size_t i;
	size_t j;

	fputs("\"menus\":[", stdout);
	for (i = 0; i < mt->len; i++) {
		struct menu_node_rec *rec = &mt->items[i];
		struct menu *m = rec->menu;
		const char *title = menu_get_prompt(m);
		const char *sym_name = (m->sym && m->sym->name) ? m->sym->name : "";
		bool is_menu = (m->prompt && m->prompt->type == P_MENU);
		bool is_choice = (m->sym && sym_is_choice(m->sym));
		bool is_comment = (m->prompt && m->prompt->type == P_COMMENT);
		bool visible = menu_is_visible(m);
		const char *src_file = KCONFIG_MENU_FILENAME(m);

		if (i > 0)
			putchar(',');
		printf("{\"id\":\"m%d\",\"parent_id\":", rec->id);
		if (rec->parent_id >= 0)
			printf("\"m%d\"", rec->parent_id);
		else
			fputs("\"\"", stdout);
		fputs(",\"title\":", stdout);
		print_json_string(title ? title : "");
		fputs(",\"symbol_name\":", stdout);
		print_json_string(sym_name);
		printf(",\"is_menu\":%s,\"is_choice\":%s,\"is_comment\":%s,\"visible\":%s",
		       is_menu ? "true" : "false",
		       is_choice ? "true" : "false",
		       is_comment ? "true" : "false",
		       visible ? "true" : "false");
		fputs(",\"menu_path\":[", stdout);
		for (j = 0; j < rec->path_len; j++) {
			if (j > 0)
				putchar(',');
			print_json_string(rec->path[j]);
		}
		fputs("],\"child_ids\":[", stdout);
		for (j = 0; j < rec->child_len; j++) {
			if (j > 0)
				putchar(',');
			printf("\"m%d\"", rec->child_ids[j]);
		}
		fputs("],\"source_file\":", stdout);
		print_json_string(src_file);
		printf(",\"source_line\":%u}", m->lineno);
	}
	putchar(']');
}

static void emit_symbols(struct menu_table *mt)
{
	int i;
	struct symbol *sym;
	bool first_sym = true;

	fputs("\"symbols\":[", stdout);
	(void)i;
	FOR_EACH_SYMBOL(i, sym) {
		struct menu_node_rec *mrec;
		struct property *prop;
		const char *prompt;
		const char *help = "";
		const char *src_file = "";
		unsigned int src_line = 0;
		const char *val;
		bool visible;
		bool changeable;
		bool has_range = false;
		long long range_min = 0;
		long long range_max = 0;
		struct sym_list deps = { NULL, 0, 0 };
		size_t j;
		bool first_item;

		/* A quoted literal such as "aarch64" is not a setting. Emitting it
		 * would shadow BR2_aarch64 when the client adds domain prefixes. */
		if (!sym || !sym->name || !sym->name[0] || (sym->flags & SYMBOL_CONST))
			continue;

		mrec = find_menu_for_sym(mt, sym);
		prompt = sym_first_prompt(sym);
		if (mrec && mrec->menu) {
			if (mrec->menu->help)
				help = mrec->menu->help;
			src_file = KCONFIG_MENU_FILENAME(mrec->menu);
			src_line = mrec->menu->lineno;
		} else if (sym->prop) {
			src_file = KCONFIG_PROP_FILENAME(sym->prop);
			src_line = sym->prop->lineno;
		}

		val = sym_get_string_value(sym);
		visible = (sym->visible != no);
		if (mrec && mrec->menu && mrec->menu->prompt)
			visible = menu_is_visible(mrec->menu);
		changeable = KCONFIG_SYM_CHANGEABLE(sym);

		for (prop = sym->prop; prop; prop = prop->next) {
			if (prop->type == P_RANGE && prop->expr && prop->expr->left.sym && prop->expr->right.sym) {
				const char *lo = sym_get_string_value(prop->expr->left.sym);
				const char *hi = sym_get_string_value(prop->expr->right.sym);
				if ((!lo || !lo[0]) && prop->expr->left.sym->name)
					lo = prop->expr->left.sym->name;
				if ((!hi || !hi[0]) && prop->expr->right.sym->name)
					hi = prop->expr->right.sym->name;
				if (lo && hi) {
					range_min = strtoll(lo, NULL, 0);
					range_max = strtoll(hi, NULL, 0);
					has_range = true;
				}
			}
			if (prop->type == P_PROMPT && prop->visible.expr)
				collect_expr_syms(prop->visible.expr, &deps);
		}
		collect_expr_syms(sym->dir_dep.expr, &deps);
		if (mrec && mrec->menu && mrec->menu->dep)
			collect_expr_syms(mrec->menu->dep, &deps);

		if (!first_sym)
			putchar(',');
		first_sym = false;

		fputs("{\"name\":", stdout);
		print_json_string(sym->name);
		fputs(",\"type\":", stdout);
		print_json_string(sym_type_string(sym));
		fputs(",\"prompt\":", stdout);
		print_json_string(prompt ? prompt : "");
		fputs(",\"help\":", stdout);
		print_json_string(help ? help : "");
		fputs(",\"menu_path\":[", stdout);
		if (mrec) {
			for (j = 0; j < mrec->path_len; j++) {
				if (j > 0)
					putchar(',');
				print_json_string(mrec->path[j]);
			}
		}
		fputs("],\"choice_group_id\":", stdout);
#ifdef HAVE_SYM_IS_CHOICE_VALUE
		if (sym_is_choice_value(sym) && mrec && mrec->choice_group_id >= 0)
#else
		if (mrec && mrec->choice_group_id >= 0)
#endif
			printf("\"m%d\"", mrec->choice_group_id);
		else
			fputs("\"\"", stdout);
		fputs(",\"source_file\":", stdout);
		print_json_string(src_file);
		printf(",\"source_line\":%u,\"value\":", src_line);
		print_json_string(val ? val : "");
		printf(",\"visible\":%s,\"changeable\":%s,\"allowed\":[",
		       visible ? "true" : "false",
		       changeable ? "true" : "false");

		first_item = true;
		if (sym_get_type(sym) == S_BOOLEAN || sym_get_type(sym) == S_TRISTATE) {
			if (sym_tristate_within_range(sym, no)) {
				fputs("\"n\"", stdout);
				first_item = false;
			}
			if (sym_get_type(sym) == S_TRISTATE && sym_tristate_within_range(sym, mod)) {
				if (!first_item)
					putchar(',');
				fputs("\"m\"", stdout);
				first_item = false;
			}
			if (sym_tristate_within_range(sym, yes)) {
				if (!first_item)
					putchar(',');
				fputs("\"y\"", stdout);
			}
		}

		fputs("],\"depends_expr\":", stdout);
		if (sym->dir_dep.expr)
			print_expr_json(sym->dir_dep.expr);
		else if (mrec && mrec->menu && mrec->menu->dep)
			print_expr_json(mrec->menu->dep);
		else
			fputs("\"\"", stdout);

		fputs(",\"rev_dep_expr\":", stdout);
		print_expr_json(sym->rev_dep.expr);

		fputs(",\"implied_expr\":", stdout);
#if KCONFIG_HAS_IMPLY
		print_expr_json(sym->implied.expr);
#else
		fputs("\"\"", stdout);
#endif

		fputs(",\"selects\":[", stdout);
		first_item = true;
		for (prop = sym->prop; prop; prop = prop->next) {
			if (prop->type == P_SELECT && prop->expr && prop->expr->type == E_SYMBOL &&
			    prop->expr->left.sym && prop->expr->left.sym->name) {
				if (!first_item)
					putchar(',');
				print_json_string(prop->expr->left.sym->name);
				first_item = false;
			}
		}

		fputs("],\"implies\":[", stdout);
		first_item = true;
#if KCONFIG_HAS_IMPLY
		for (prop = sym->prop; prop; prop = prop->next) {
			if (prop->type == P_IMPLY && prop->expr && prop->expr->type == E_SYMBOL &&
			    prop->expr->left.sym && prop->expr->left.sym->name) {
				if (!first_item)
					putchar(',');
				print_json_string(prop->expr->left.sym->name);
				first_item = false;
			}
		}
#endif

		fputs("],\"dep_symbols\":[", stdout);
		for (j = 0; j < deps.len; j++) {
			struct symbol *ds = deps.items[j];
			const char *dval = sym_get_string_value(ds);
			const char *dprompt = sym_first_prompt(ds);

			if (j > 0)
				putchar(',');
			fputs("{\"name\":", stdout);
			print_json_string(ds->name);
			fputs(",\"value\":", stdout);
			print_json_string(dval ? dval : "");
			fputs(",\"prompt\":", stdout);
			print_json_string(dprompt ? dprompt : "");
			putchar('}');
		}
		free(deps.items);

		printf("],\"range_min\":%lld,\"range_max\":%lld,\"has_range\":%s}",
		       range_min, range_max, has_range ? "true" : "false");
	}
	putchar(']');
}

int main(int argc, char **argv)
{
	const char *kconfig_file;
	const char *config_file;
	const char *write_path = NULL;
	int i;
	struct symbol *sym;
	struct menu_table mt;

	if (argc < 3) {
		fprintf(stderr, "usage: %s <kconfig-root-file> <config-file> [--write-config <out-path>]\n", argv[0]);
		return 2;
	}

	kconfig_file = argv[1];
	config_file = argv[2];
	for (i = 3; i < argc; i++) {
		if (strcmp(argv[i], "--write-config") == 0 && i + 1 < argc) {
			write_path = argv[++i];
		} else {
			fprintf(stderr, "unknown argument: %s\n", argv[i]);
			return 2;
		}
	}

	conf_parse(kconfig_file);
	if (config_file && config_file[0] && strcmp(config_file, "-") != 0)
		conf_read(config_file);
	else
		conf_read(NULL);

	(void)i;
	FOR_EACH_SYMBOL(i, sym)
		sym_calc_value(sym);

	if (write_path) {
		if (conf_write(write_path) != 0) {
			fprintf(stderr, "failed to write config: %s\n", write_path);
			return 1;
		}
	}

	mt_init(&mt);
	walk_menu(&mt, rootmenu.list, -1, -1, NULL, 0);

	putchar('{');
	emit_menus(&mt);
	putchar(',');
	emit_symbols(&mt);
	fputs("}\n", stdout);

	for (i = 0; i < (int)mt.len; i++) {
		free(mt.items[i].path);
		free(mt.items[i].child_ids);
	}
	free(mt.items);
	return 0;
}
