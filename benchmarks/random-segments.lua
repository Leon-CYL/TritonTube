-- Pass the number of video chunks for each lecture part after wrk's --.
local thread_id = 0
local counts = {}

function setup(thread)
  thread:set("thread_id", thread_id)
  thread_id = thread_id + 1
end

function init(args)
  for i = 1, 4 do
    counts[i] = assert(tonumber(args[i]), "expected four lecture chunk counts")
    assert(counts[i] >= 2, "each lecture needs at least two chunks")
  end
  math.randomseed(42 + thread_id)
end

request = function()
  local part = math.random(#counts)
  local video = "Lec01-Part" .. part
  local hot = math.ceil(counts[part] * 0.2)
  local segment
  if math.random(100) <= 80 then
    segment = math.random(1, hot)
  else
    segment = math.random(hot + 1, counts[part])
  end

  local filename = string.format("chunk-0-%05d.m4s", segment)
  return wrk.format("GET", "/content/" .. video .. "/" .. filename)
end
