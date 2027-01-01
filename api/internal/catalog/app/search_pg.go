package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"niceshoply/api/internal/platform/apperr"
	"niceshoply/api/internal/platform/db"
)

// pgSearch 是 SearchPort 的 PostgreSQL 实现（模块内部，不跨模块）：
//   - 关键词：product_translations.search_vector @@ plainto_tsquery('simple', q)（迁移 20270101000013 生成列）
//     OR 名称 ILIKE 子串回退（中文等 simple 分词无法切词的场景）；
//   - 价格：任一 SKU price_minor 落在闭区间；价格排序以商品最低 SKU 价为键；
//   - 属性：catalog.product_attributes 按 definition_id（含 number 区间）；选项：SKU option_values 快照（含自由文本）；
//   - 排序/游标：newest 使用旧版 (created_at|id) 游标，其他排序使用 v2 游标并校验排序一致。
//
// 所有查询均以 tenant_id 为条件，且只返回 published 商品。
type pgSearch struct {
	d *db.DB
}

// newPGSearch 构造 PostgreSQL SearchPort。
func newPGSearch(d *db.DB) SearchPort { return &pgSearch{d: d} }

// escapeLike 转义 ILIKE 通配符（%、_、\），关键词按字面子串匹配。
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// sqlBuilder 组装带编号参数的 SQL。
type sqlBuilder struct {
	args []any
}

func (b *sqlBuilder) ph(v any) string {
	b.args = append(b.args, v)
	return "$" + strconv.Itoa(len(b.args))
}

// numericTextValue 仅当文本可解析为 numeric 时返回数值，否则 NULL（避免非法数值文本导致查询报错）。
const numericTextValue = `CASE WHEN pg_input_is_valid(pa.value, 'numeric') THEN pa.value::numeric END`

func (p *pgSearch) Search(ctx context.Context, q SearchQuery) (SearchPage, error) {
	if q.Limit <= 0 {
		q.Limit = 20
	}
	if q.Sort == SortRelevance && q.Keyword == "" {
		return SearchPage{}, apperr.Validation("sort", "relevance requires a keyword")
	}
	sb := &sqlBuilder{}
	sb.args = append(sb.args, q.TenantID)
	conds := []string{"p.tenant_id = $1::uuid", "p.status = 'published'"}
	var joins []string
	selectCols := []string{"p.id::text", "'' AS sort_key", "p.created_at"}
	order := "ORDER BY p.created_at DESC, p.id DESC"
	// cursorWhere 按当前排序生成「严格位于游标之后」的条件（仅在实际带游标时调用，避免多出未引用的参数）。
	cursorWhere := func(cur searchCursor) string {
		return fmt.Sprintf("(p.created_at, p.id) < (%s::timestamptz, %s::uuid)", sb.ph(cur.Ts), sb.ph(cur.ID))
	}

	if kw := q.Keyword; kw != "" {
		tsq := "plainto_tsquery('simple', " + sb.ph(kw) + ")"
		pat := sb.ph("%" + escapeLike(kw) + "%")
		conds = append(conds, fmt.Sprintf(`EXISTS (SELECT 1 FROM catalog.product_translations t
			WHERE t.tenant_id = p.tenant_id AND t.product_id = p.id
			  AND (t.search_vector @@ %s OR t.name ILIKE %s))`, tsq, pat))
		// 相关度：取各语言翻译中最高 ts_rank（名称 A > 描述 B > SEO 标题 C）；仅名称子串命中时为 0。
		rank := fmt.Sprintf(`COALESCE((SELECT max(ts_rank(t.search_vector, %s)) FROM catalog.product_translations t
			WHERE t.tenant_id = p.tenant_id AND t.product_id = p.id), 0)`, tsq)
		if q.Sort == SortRelevance {
			selectCols[1] = rank + "::text AS sort_key"
			order = "ORDER BY " + rank + " DESC, p.created_at DESC, p.id DESC"
			cursorWhere = func(cur searchCursor) string {
				return fmt.Sprintf("(%s, p.created_at, p.id) < (%s::real, %s::timestamptz, %s::uuid)",
					rank, sb.ph(cur.Key), sb.ph(cur.Ts), sb.ph(cur.ID))
			}
		}
	}
	if c := q.Collection; c != "" {
		conds = append(conds, fmt.Sprintf(`EXISTS (SELECT 1 FROM catalog.product_categories pc
			JOIN catalog.categories c ON c.tenant_id = pc.tenant_id AND c.id = pc.category_id
			WHERE pc.tenant_id = p.tenant_id AND pc.product_id = p.id AND c.handle = %s AND c.is_published = TRUE)`, sb.ph(c)))
	}
	if h := q.Handle; h != "" {
		conds = append(conds, "p.handle = "+sb.ph(h))
	}
	if q.MinPrice != nil || q.MaxPrice != nil {
		parts := []string{"k.tenant_id = p.tenant_id", "k.product_id = p.id"}
		if q.MinPrice != nil {
			parts = append(parts, "k.price_minor >= "+sb.ph(*q.MinPrice))
		}
		if q.MaxPrice != nil {
			parts = append(parts, "k.price_minor <= "+sb.ph(*q.MaxPrice))
		}
		conds = append(conds, "EXISTS (SELECT 1 FROM catalog.skus k WHERE "+strings.Join(parts, " AND ")+")")
	}
	for _, f := range q.Attributes {
		cond, err := attributeCondition(sb, f)
		if err != nil {
			return SearchPage{}, err
		}
		conds = append(conds, cond)
	}

	switch q.Sort {
	case SortPriceAsc, SortPriceDesc:
		joins = append(joins, `LEFT JOIN LATERAL (SELECT min(k.price_minor) AS min_price FROM catalog.skus k
			WHERE k.tenant_id = p.tenant_id AND k.product_id = p.id) pp ON TRUE`)
		key := "COALESCE(pp.min_price, 0)"
		dir, cmp := "ASC", ">"
		if q.Sort == SortPriceDesc {
			dir, cmp = "DESC", "<"
		}
		selectCols[1] = key + "::text AS sort_key"
		order = "ORDER BY " + key + " " + dir + ", p.id " + dir
		cursorWhere = func(cur searchCursor) string {
			return fmt.Sprintf("(%s, p.id) %s (%s::bigint, %s::uuid)", key, cmp, sb.ph(cur.Key), sb.ph(cur.ID))
		}
	case SortNameAsc:
		locale := sb.ph(q.Locale)
		base := sb.ph(baseLang(q.Locale))
		joins = append(joins, fmt.Sprintf(`LEFT JOIN LATERAL (SELECT t.name FROM catalog.product_translations t
			WHERE t.tenant_id = p.tenant_id AND t.product_id = p.id
			ORDER BY lower(t.locale) = lower(%[1]s) DESC, lower(split_part(t.locale, '-', 1)) = lower(%[2]s) DESC,
			         lower(t.locale) = 'en' DESC, t.locale ASC
			LIMIT 1) nt ON TRUE`, locale, base))
		key := "COALESCE(nt.name, '')"
		selectCols[1] = key + " AS sort_key"
		order = "ORDER BY " + key + " ASC, p.id ASC"
		cursorWhere = func(cur searchCursor) string {
			return fmt.Sprintf("(%s, p.id) > (%s, %s::uuid)", key, sb.ph(cur.Key), sb.ph(cur.ID))
		}
	}

	if q.Cursor != "" {
		cur, err := decodeSearchCursor(q.Cursor, q.Sort)
		if err != nil {
			return SearchPage{}, err
		}
		conds = append(conds, cursorWhere(cur))
	}

	fetch := q.Limit + 1
	if q.Sort == SortNamePage {
		fetch = q.Limit // search_v2 示范：单页返回，不探测下一页
	}
	sqlStr := "SELECT " + strings.Join(selectCols, ", ") + " FROM catalog.products p"
	if len(joins) > 0 {
		sqlStr += " " + strings.Join(joins, " ")
	}
	sqlStr += " WHERE " + strings.Join(conds, " AND ") + " " + order + " LIMIT " + sb.ph(fetch)
	rows, err := p.d.Q(ctx).Query(ctx, sqlStr, sb.args...)
	if err != nil {
		return SearchPage{}, err
	}
	defer rows.Close()
	type row struct {
		id        string
		key       string
		createdAt time.Time
	}
	var items []row
	for rows.Next() {
		var it row
		if err := rows.Scan(&it.id, &it.key, &it.createdAt); err != nil {
			return SearchPage{}, err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return SearchPage{}, err
	}
	page := SearchPage{IDs: []string{}}
	if len(items) > q.Limit {
		items = items[:q.Limit]
		last := items[len(items)-1]
		switch q.Sort {
		case SortNewest:
			page.Next = encodeCursor(last.createdAt, last.id)
		case SortNamePage:
			page.Next = ""
		default:
			page.Next = encodeSearchCursor(searchCursor{Sort: string(q.Sort), Key: last.key, Ts: last.createdAt.UTC().Format(time.RFC3339Nano), ID: last.id})
		}
	}
	for _, it := range items {
		page.IDs = append(page.IDs, it.id)
	}
	return page, nil
}

func attributeCondition(sb *sqlBuilder, f AttributeFilter) (string, error) {
	switch f.Kind {
	case FilterAttributeExact:
		return "EXISTS (SELECT 1 FROM catalog.product_attributes pa WHERE pa.tenant_id = p.tenant_id AND pa.product_id = p.id" +
			" AND pa.definition_id = " + sb.ph(f.DefID) + "::uuid AND pa.value = ANY(" + sb.ph(f.Values) + "))", nil
	case FilterAttributeRange:
		parts := []string{"pa.tenant_id = p.tenant_id", "pa.product_id = p.id", "pa.definition_id = " + sb.ph(f.DefID) + "::uuid"}
		if f.Min != nil {
			parts = append(parts, numericTextValue+" >= "+sb.ph(*f.Min)+"::numeric")
		}
		if f.Max != nil {
			parts = append(parts, numericTextValue+" <= "+sb.ph(*f.Max)+"::numeric")
		}
		return "EXISTS (SELECT 1 FROM catalog.product_attributes pa WHERE " + strings.Join(parts, " AND ") + ")", nil
	case FilterOptionExact:
		name := sb.ph(f.Key)
		vals := sb.ph(f.Values)
		// 选项按 SKU option_values 快照匹配（select 与自由文本选项统一），通过 option_id 关联商品选项定义，名称匹配作为回退。
		return "EXISTS (SELECT 1 FROM catalog.skus k" +
			" JOIN catalog.product_options o ON o.tenant_id = k.tenant_id AND o.product_id = k.product_id" +
			" WHERE k.tenant_id = p.tenant_id AND k.product_id = p.id AND lower(o.name) = " + name +
			" AND EXISTS (SELECT 1 FROM jsonb_array_elements(k.option_values) e" +
			" WHERE (lower(e->>'option_id') = o.id::text OR lower(e->>'option_name') = " + name + ")" +
			" AND e->>'value' = ANY(" + vals + ")))", nil
	}
	return "", apperr.New(apperr.CodeInternal, "unsupported attribute filter kind")
}

func baseLang(locale string) string {
	return strings.ToLower(strings.SplitN(locale, "-", 2)[0])
}
