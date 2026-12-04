if .error then "error: \(.error)"
  elif .inspected != true then "UNCHECKED"
  else
    (if $ct == "audiobook" then ["m4b","mp3","m4a","mp4","flac","ogg","opus","aac","wma","wav"]
     else ["epub"] end) as $good
    | ["exe","msi","bat","cmd","scr","com","lnk","js","vbs","ps1","jar","apk","dll","iso","sh"] as $danger
    | [.files[].path | ascii_downcase | split(".") | if length > 1 then last else "" end] as $ext
    | ([$ext[] | select(IN($danger[]))] | unique) as $found
    | [ (if ($found | length) > 0 then "dangerous files: \($found | join(","))" else empty end),
        (if any($ext[]; IN($good[])) then empty else "no book file inside" end),
        (if .plan.is_pack and ($ct == "ebook" or ([.plan.books[].series_position | select(. != null)] | unique | length) >= 2)
         then "contains \(.plan.books | length) books" else empty end) ]
    | if length == 0 then "OK" else join("; ") end
  end
