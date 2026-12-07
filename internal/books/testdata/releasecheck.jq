def norm: ascii_downcase | gsub("&amp;"; "&") | gsub("\\s*&\\s*"; " and ")
    | gsub("[àáâãäå]"; "a") | gsub("[èéêë]"; "e") | gsub("[ìíîï]"; "i") | gsub("[òóôõöø]"; "o") | gsub("[ùúûü]"; "u")
    | gsub("ñ"; "n") | gsub("ç"; "c") | gsub("\\\\?[\\x27’`]"; "") | gsub("[._\\s]+"; " ");
  def words: norm | gsub("[^a-z0-9]+"; " ") | split(" ") | map(select(length > 0));
  def stop: IN("the","a","an","of","and","to","in","on","for","by");
  def inlist($l): . as $x | any($l[]; . == $x);
  def allin($l): all(.[]; inlist($l));
  def tagged($w): test("(?:^|[-–—:()\\[\\]{}|,/~+]\\s*)\($w)\\b|\\b\($w)(?=\\s*(?:$|[-–—()\\[\\]{}|,/~+]|\\d"
    + "|(?:edition|version|ebook|epub|mobi|azw3|pdf|retail|translation|language|audiobook|m4b|mp3|unabridged)\\b))");
  def phrase: words | . as $w | [range(0; length) as $k | $w[$k]
    | if $k == ($w | length) - 1 then . elif stop then "(?:\(.)[^a-z0-9]+)?" else "\(.)[^a-z0-9]+" end] | join("");
  .book as $b
  | ($b.authors | map(words | map(select(length >= 3))) | map(select(length > 0))) as $authors
  | ($b.title | split(":")) as $split
  | ([$b.title] + (if ($split | length) == 2 and ($split[0] | words | length) > 0 and ($split[0] | words | allin($b.series_name // "" | words))
                   then [$split[1]] else [] end) | map(phrase) | map(select(length > 0))) as $phrases
  | ("(?:^|[-–—:()\\[\\]{}|,/~+]\\s*" + ([$authors[][] | "|\\b\(.)\\s+"] | join("")) + ")") as $before
  | ("(?=\\s*[-–—()\\[\\]{}|,/~+]|\\s*$|\\s*:\\s*(?:(?:book|bk|vol|volume|(?:an? )?(?:novel|novella|short story|fable|memoir))\\b|[(\\[])"
      + "|\\s*:[^:]*\\b(?:book|bk|vol|volume) ?\\d"
      + "|\\s+(?:by|epub|mobi|azw3|ebook|retail|unabridged|audiobook|m4b|mp3|\\d+ ?kbps|(?:19|20)\\d\\d)\\b"
      + ([$authors[][] | "|\\s+(?:and |& )?\(.)\\b"] | join("")) + ")") as $after
  | ([$b.title, ($b.series_name // ""), ($b.authors | join(" "))] | join(" ") | words) as $ours
  | ["edition","deluxe","illustrated","anniversary","annotated","novel","special","collector","collectors","unabridged","book","volume","vol","part"] as $generic
  | ([$search[0].books[]? | select(.provider_id != $b.provider_id) | {t: .title, w: (.title | words | map(select(stop | not)))}
      | select(any(.w[]; (inlist($ours) or inlist($generic)) | not))]) as $similar
  | ["collection","coleccion","omnibus","boxset","box","boxed","bundle","books","tomos","integrale","trilogy","duology","anthology","compendium"] as $packwords
  | ["sample","excerpt","preview","teaser","summary","sparknotes","cliffsnotes","workbook","guide","analysis",
     "abridged","condensed","dramatized","dramatised","dramatization","dramatisation","radio","bbc","cast",
     "graphic","graphicaudio","comic","comics","manga","adaptation","dcp","webp","ocr","scan","scanned",
     "discussion","720p","1080p","2160p","x264","x265","hevc","bluray","webrip","season"] as $badwords
  | {"en":["english","eng"],"de":["german","deutsch","ger"],"fr":["french","francais","vf"],
     "es":["spanish","espanol","espa","castellano","spa"],"it":["italian","italiano","ita"],"nl":["dutch","nederlands"],
     "pt":["portuguese","portugues"],"ru":["russian"],"pl":["polish","polski"],"ca":["catalan","catala","catal"],
     "sv":["swedish","svenska"],"da":["danish","dansk"],"no":["norwegian","norsk"],"fi":["finnish","suomi"],
     "cs":["czech","cesky"],"hu":["hungarian","magyar"],"tr":["turkish","turkce"]} as $langs
  | ([$langs | to_entries[] | select(.key != $lang) | .value[]]) as $foreign
  | (if $ct == "audiobook" then {"m4b":0,"mp3":1,"m4a":2} else {"epub":0} end) as $rank
  | [.releases | to_entries[] | .value + {i: .key}]
  | map(. + {fmt: (if $ct == "ebook" and (.title | ascii_downcase | test("\\bepub\\b")) then "epub"
      else .format // ([.title | ascii_downcase | scan("\\b(epub|azw3|mobi|pdf|m4b|mp3|m4a|cbz|cbr|djvu|fb2)\\b")] | first | .[0]?) end)})
  | map(. + {r: (if .fmt == null then 5 else $rank[.fmt | ascii_downcase] end)})
  | map(select(.r != null))
  | map(select(.protocol != "torrent" or (.seeders // 0) >= 1))
  | map(select(.language == null or .language == $lang))
  | map(
      ([.title, (.extra.book_title // "" | tostring), (.extra.author // "" | tostring)] | join(" ")) as $text
      | ([.title, (.extra.book_title // "" | tostring)]) as $names
      | ($text | words) as $hay
      | ($text | norm) as $raw
      | ([$raw | scan("(?:#|\\bbook ?|\\bbk ?|\\bvol(?:ume)? ?)(\\d+)") | .[0] | tonumber]
         + (if $b.series_name then [$raw | scan(($b.series_name | phrase) + " (\\d{1,2})\\b") | .[0] | tonumber] else [] end)) as $nums
      | ($b.series_position != null and ($nums | length) > 0 and all($nums[]; . == ($b.series_position | floor))) as $onevolume
      | . + {problems: (
          (if any($phrases[] as $p | $names[] | norm | test($before + $p + $after); .)
             then [] else ["title not in name"] end)
          + (if ($authors | length) == 0 or any($authors[]; allin($hay)) then [] else ["author not in name"] end)
          + [$similar[] | select(.w | allin($hay)) | "looks like \(.t)"]
          + (if $b.series_position != null and ($nums | length) > 0
                and (any($nums[]; . == ($b.series_position | floor)) | not)
             then ["series #\($nums | map(tostring) | join(",")), want #\($b.series_position | if . == floor then floor else . end)"] else [] end)
          + (if ($raw | test("(\\bbooks?|\\bvols?|\\bvolumes?|#) ?\\d+ ?(-|to|&|and) ?\\d+|complete (series|collection|saga|set)"))
                or any($packwords[]; inlist($hay) and (inlist($ours) | not) and ((IN("trilogy","duology") and $onevolume) | not))
             then ["several books"] else [] end)
          + [$badwords[] | select(inlist($hay) and (inlist($ours) | not)) | "bad copy: \(.)"]
          + (if any($foreign[] as $w | select($w | inlist($ours) | not) | $names[] | norm | tagged($w); .)
             then ["other language"] else [] end)
          + (if $ct == "ebook" and ((.extra.files // 0) | tonumber? // 0) > 3 then ["several books (\(.extra.files) files)"] else [] end)
          + (if (.extra.publisher // "" | tostring | ascii_downcase | test("royalroad|wattpad|archiveofourown|fanfiction|scribblehub"))
             then ["bad copy: web serial"] else [] end)
        )})
  | ([.[] | select((.problems | length) == 0) | .size_bytes | select(. != null and . > 0)] | sort) as $sizes
  | (if ($sizes | length) > 0 then $sizes[($sizes | length) / 2 | floor] else null end) as $median
  | (if $median then ([$sizes[] | select(. <= 2.5 * $median)] | max) else null end) as $ref
  | map(.problems += (
        if .size_bytes == null then []
        elif $ct == "ebook" and .size_bytes < 100000 then ["too small"]
        elif $ct == "ebook" and .size_bytes > 100000000 then ["too big for one ebook"]
        elif $ct == "audiobook" and .size_bytes < 100000000 then ["small for an audiobook"]
        elif $ct == "audiobook" and ($sizes | length) >= 2 and .size_bytes < 0.67 * $ref then ["smaller than other copies"]
        elif $ct == "audiobook" and ($sizes | length) >= 3 and .size_bytes > 3 * $median then ["much bigger than other copies"]
        else [] end))
  | sort_by((.problems | length > 0), .r, (if .protocol == "torrent" then 1 else 0 end), -(.seeders // 0), -(.extra.downloads // 0))
  | .[:10][]
  | [.i, (.fmt // "?"), .protocol, (.seeders // "-"), (.size // "?"),
     (if (.problems | length) == 0 then "OK" else (.problems | join("; ")) end), .title] | @tsv
