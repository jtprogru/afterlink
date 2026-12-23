import nh3
from bs4 import Tag

from .images import image_id, image_url
from .ports import Record
from .sources import for_record

TAGS = set(
    "p div span br hr h2 h3 h4 h5 h6 ul ol li dl dt dd blockquote pre code kbd samp "
    "strong b em i u s del ins small sub sup mark abbr a figure figcaption img details summary "
    "table caption thead tbody tfoot tr th td".split()
)


def reader_html(body: Tag, record: Record, images: dict[str, str]) -> str:
    hosts = for_record(record).source.image_hosts
    local: set[str] = set()
    for link in body.select("a[href]"):
        href = str(link["href"])
        if href.startswith(record.url + "#"):
            link["href"] = "#section-" + href.split("#", 1)[1]
            link.attrs.pop("target", None)
        else:
            link["target"] = "_blank"
    for tag in body.select("h1"):
        tag.name = "h2"
    for tag in body.select("img"):
        url = image_url(tag, hosts)
        key = image_id(url) if url else ""
        alt = str(tag.get("alt", "")).strip()
        if key in images:
            src = f"/articles/{record.id}/assets/{key}.{images[key]}"
            # Keep the first local illustration eager, regardless of the source's hints.
            if local:
                tag["loading"] = "lazy"
            else:
                tag.attrs.pop("loading", None)
            local.add(src)
            tag["src"] = src
            tag["alt"] = alt
        else:
            tag.name = "span"
            tag.attrs.clear()
            tag["class"] = "missing-image"
            tag.string = f"[ {alt or 'Изображение недоступно локально'} ]"

    def filter_attribute(tag: str, name: str, value: str) -> str | None:
        if name == "src" and value not in local:
            return None
        return value

    return nh3.clean(
        str(body),
        tags=TAGS,
        clean_content_tags={"script", "style", "iframe", "object", "svg", "math", "template"},
        attributes={
            "*": {"id"},
            "a": {"href", "title"},
            "img": {"src", "alt"},
            "ol": {"start"},
            "td": {"colspan", "rowspan"},
            "th": {"colspan", "rowspan", "scope"},
        },
        allowed_classes={"span": {"missing-image"}},
        url_schemes={"https", "http", "mailto"},
        attribute_filter=filter_attribute,
        id_prefix="section-",
        tag_attribute_values={"a": {"target": {"_blank"}}, "img": {"loading": {"lazy"}}},
        set_tag_attribute_values={"pre": {"tabindex": "0"}, "table": {"tabindex": "0"}},
    )
