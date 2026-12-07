typedef unsigned char byte;
typedef unsigned int word;

void density_prefix(word *totals, const int *owners, const byte *occupied, const double *floors, int width,
                    int height, word scale) {
  const int stride = width + 1;
  for (int x = 0; x <= width; x++) totals[x] = 0;
  for (int y = 0; y < height; y++) {
    const int base = y * width;
    word row = 0, *out = totals + (y + 1) * stride;
    out[0] = 0;
    for (int x = 0; x < width; x++) {
      const int cell = base + x;
      if (y < floors[x]) row += 1 + (occupied[cell] || (owners && owners[cell]) ? scale : 0);
      out[x + 1] = out[x + 1 - stride] + row;
    }
  }
}

static word window(const word *top, const word *bottom, int x, int width, int r) {
  int left = x - r, right = x + r + 1;
  if (left < 0)
    return bottom[width] - top[width] + bottom[right] - top[right] - bottom[left + width] + top[left + width];
  if (right > width)
    return bottom[width] - top[width] + bottom[right - width] - top[right - width] - bottom[left] + top[left];
  return bottom[right] - top[right] - bottom[left] + top[left];
}

static int opposite(const byte *sex, int a, int b) { return (sex[a] | sex[b]) == 3; }
static double ordered_pair(byte first, int a, int b, int count) {
  return first == 1 ? (double)a * count + b : (double)b * count + a;
}

// Emit in the same left, upper, descending-diagonal, ascending-diagonal order for every midpoint.
int adjacent_pairs(const int *owners, const byte *sex, const byte *walls, const word *totals, int width,
                   int height, int radius, word scale, int slot_count, int first_row, int end_row,
                   double *pairs, int numerator, int denominator) {
  double *out = pairs;
  for (int y = first_row; y < end_row; y++) {
    int top_y = y < radius ? 0 : y - radius, bottom_y = y + radius + 1 < height ? y + radius + 1 : height;
    const word *top = totals ? totals + top_y * (width + 1) : 0,
               *bottom = totals ? totals + bottom_y * (width + 1) : 0;
    int left_cell = (y + 1) * width - 1, upper_left_cell = left_cell - width;
    int left = owners[left_cell], diagonal = y ? owners[upper_left_cell] : 0;
    for (int x = 0; x < width; x++) {
      const int cell = y * width + x, upper_cell = cell - width;
      int here = owners[cell], up = y ? owners[upper_cell] : 0;
      if ((sex[here] | sex[left] | sex[up] | sex[diagonal]) == 3) {
        if (!pairs) return 1;
        word area = !totals || top_y > bottom_y ? 0 : window(top, bottom, x, width, radius);
        if (!totals || (area / scale) * denominator < (area % scale) * numerator) {
          if (opposite(sex, left, here)) *out++ = ordered_pair(sex[left], left, here, slot_count);
          if (opposite(sex, up, here)) *out++ = ordered_pair(sex[up], up, here, slot_count);
          if (opposite(sex, diagonal, here) && !walls[left_cell] && !walls[upper_cell])
            *out++ = ordered_pair(sex[diagonal], diagonal, here, slot_count);
          if (opposite(sex, left, up) && !walls[upper_left_cell] && !walls[cell])
            *out++ = ordered_pair(sex[left], left, up, slot_count);
        }
      }
      left_cell = cell;
      upper_left_cell = upper_cell;
      left = here;
      diagonal = up;
    }
  }
  return pairs ? (int)(out - pairs) : 0;
}
static int wrap(int x, int width) { return (unsigned)x < (unsigned)width ? x : (x % width + width) % width; }

typedef struct { int x, y, half_width, half_height; } Center;
static int max(int a, int b) { return a > b ? a : b; }
static int min(int a, int b) { return a < b ? a : b; }
static int absolute(int x) { return x >= 0 ? x : -x; }
static int sign(int x) { return (x > 0) - (x < 0); }

typedef struct { int first, last, top, bottom; } NearbyBins;
static NearbyBins nearby_bins(Center p, int width, int height, int bin, int reach) {
  const int left = p.x - reach;
  return (NearbyBins){
    left < 0 ? (left + width) / bin - width / bin : left / bin, (p.x + reach) / bin,
    max(0, p.y - reach) / bin, min(height, p.y + reach) / bin
  };
}

// These coordinates are twice the sea coordinates, so half-cell distances
// and their ties are exact. Rank is the immutable order of the center rows.
void nearest_bodies(const Center *fish, int count, int width, int height, int bin, int widest,
                    int *heads, int *links, int *nearest, int *gaps) {
  const int columns = width / bin, rows = height / bin + 1;
  for (int i = 0; i < rows * columns; i++) heads[i] = -1;
  for (int i = count - 1; i >= 0; i--) {
    const int key = fish[i].y / bin * columns + fish[i].x / bin;
    links[i] = heads[key];
    heads[key] = i;
    nearest[i] = -1;
    gaps[i] = 4;
  }
  for (int i = 0; i < count; i++) {
    const Center p = fish[i];
    const int reach = min(24, 4 + widest + max(p.half_width, p.half_height));
    const NearbyBins area = nearby_bins(p, width, height, bin, reach);
    for (int y = area.top; y <= area.bottom; y++) for (int x = area.first; x <= area.last; x++) {
      int column = x, center = p.x;
      if (column < 0) { column += columns; center += width; }
      else if (column >= columns) { column -= columns; center -= width; }
      for (int j = heads[y * columns + column]; j >= 0; j = links[j]) {
        if (j <= i) continue;
        const Center q = fish[j];
        const int dx = absolute(q.x - center), dy = absolute(q.y - p.y);
        if (dx > 24 || dy > 24) continue;
        const int gap = max(dx - p.half_width - q.half_width, dy - p.half_height - q.half_height);
        if (gap <= gaps[i] && (gap < gaps[i] || nearest[i] < 0 || j < nearest[i])) {
          nearest[i] = j;
          gaps[i] = gap;
        }
        if (gap <= gaps[j] && (gap < gaps[j] || nearest[j] < 0 || i < nearest[j])) {
          nearest[j] = i;
          gaps[j] = gap;
        }
      }
    }
  }
  // Gaps are no longer needed. Reuse their storage for the escape directions.
  for (int i = 0; i < count; i++) {
    const int j = nearest[i];
    if (j < 0) { gaps[i] = -1; continue; }
    int dx = fish[i].x - fish[j].x;
    if (dx >= width / 2) dx -= width;
    else if (dx < -width / 2) dx += width;
    gaps[i] = 4 + sign(dx) + 3 * sign(fish[i].y - fish[j].y);
  }
}

// The same spatial index serves schools in open water. Keep the first four
// free fish by exact doubled distance, then by their canonical slot.
int school_companions(const Center *fish, int i, int width, int height, int bin,
                      const int *heads, const int *links, const byte *available, int *picked) {
  const Center p = fish[i];
  const int columns = width / bin;
  const NearbyBins area = nearby_bins(p, width, height, bin, 24);
  int count = 0, distances[4];
  for (int y = area.top; y <= area.bottom; y++) for (int x = area.first; x <= area.last; x++) {
    int column = x, center = p.x;
    if (column < 0) { column += columns; center += width; }
    else if (column >= columns) { column -= columns; center -= width; }
    for (int j = heads[y * columns + column]; j >= 0; j = links[j]) {
      if (j == i || !available[j]) continue;
      const int distance = max(absolute(fish[j].x - center), absolute(fish[j].y - p.y));
      if (distance > 24 || (count == 4 && (distance > distances[3] || (distance == distances[3] && j >= picked[3])))) continue;
      int place = min(count, 3);
      if (count < 4) count++;
      while (place > 0 && (distances[place - 1] > distance || (distances[place - 1] == distance && picked[place - 1] > j))) {
        distances[place] = distances[place - 1];
        picked[place] = picked[place - 1];
        place--;
      }
      distances[place] = distance;
      picked[place] = j;
    }
  }
  return count;
}

void school_leaders(const Center *fish, int count, int width, int height, int bin,
                    const int *heads, const int *links, byte *available, int *leaders) {
  for (int i = 0; i < count; i++) leaders[i] = 0;
  for (int i = 0; i < count; i++) {
    if (!available[i]) continue;
    int picked[4];
    const int size = school_companions(fish, i, width, height, bin, heads, links, available, picked);
    if (size < 2) continue;
    available[i] = 0;
    leaders[i] = i + 1;
    for (int j = 0; j < size; j++) {
      available[picked[j]] = 0;
      leaders[picked[j]] = i + 1;
    }
  }
}

// In open water, pair order is simply the order of the occupied slot bits.
int bond_neighbors(const Center *fish, int i, int width, int height, int bin,
                   const int *heads, const int *links, word *bits, int words, int limit, int *picked) {
  const Center p = fish[i];
  const int columns = width / bin;
  const NearbyBins area = nearby_bins(p, width, height, bin, 24);
  for (int y = area.top; y <= area.bottom; y++) for (int x = area.first; x <= area.last; x++) {
    int column = x, center = p.x;
    if (column < 0) { column += columns; center += width; }
    else if (column >= columns) { column -= columns; center -= width; }
    for (int j = heads[y * columns + column]; j >= 0; j = links[j]) {
      if (j > i && absolute(fish[j].x - center) <= 24 && absolute(fish[j].y - p.y) <= 24) bits[j >> 5] |= 1u << (j & 31);
    }
  }
  int count = 0;
  for (int w = i >> 5; w < words; w++) {
    word members = bits[w];
    bits[w] = 0;
    while (members && count < limit) {
      picked[count++] = (w << 5) + __builtin_ctz(members);
      members &= members - 1;
    }
  }
  return count;
}

// The first unobstructed contact follows the glyph order chosen by the breeding rules.
int canonical_midpoint(const byte *walls, int width, const int *male, int nm, int mx, int my, int mf,
                       const int *female, int nf, int fx, int fy, int ff) {
  for (int i = 0; i < nm; i++) {
    int px = mx + mf * male[2 * i], py = my + male[2 * i + 1];
    for (int j = 0; j < nf; j++) {
      int dy = fy + female[2 * j + 1] - py;
      if (dy < -1 || dy > 1) continue;
      int dx = fx + ff * female[2 * j] - px;
      if (dx < -1 || dx > 1) {
        dx = wrap(dx + width / 2, width) - width / 2;
        if (dx < -1 || dx > 1) continue;
      }
      if (!dx && !dy) continue;
      if (dx && dy &&
          (walls[(py + dy) * width + wrap(px, width)] || walls[py * width + wrap(px + dx, width)]))
        continue;
      return (py + (dy > 0)) * width + wrap(px + (dx > 0), width);
    }
  }
  return -1;
}
