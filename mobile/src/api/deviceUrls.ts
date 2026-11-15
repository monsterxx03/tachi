import { normalizeAddresses } from './addresses';

/**
 * 一台已配对的电脑，它的地址簿。
 *
 * 地址有两份来源：配对时那台电脑自己报的（局域网 / Tailscale），和读者手输的（端口改了、
 * IP 换了、或者想走自己的域名）。**后者必须另存**：服务端每次 ping 都会重报一份地址表，
 * `rememberAddress` 拿它整份覆盖 `urls` —— 不记着自己加过什么，读者刚改的地址十几秒后就没了。
 *
 * 所以 `urls` 是「现在可以照着试的全部地址」（合并结果，连接逻辑只读它），而 `custom` 与
 * `hidden` 是记忆：一个说「这几条是我加的」，一个说「服务端再报这条也别列出来」。
 */
export interface AddressBook {
  baseUrl: string;
  urls?: string[];
  /** 读者手输 / 改过的地址。服务端那份地址表里没有它们，所以每次合并都要再带上 */
  custom?: string[];
  /** 读者删掉的服务端地址：下次 ping 还会报上来，靠这张单子挡住 */
  hidden?: string[];
}

/** 改地址簿的三种结果：要么说一句为什么不行，要么给出新的簿子（和要试的那条地址）。 */
export type AddressChange = { error: string } | { book: AddressBook; probe?: string };

/**
 * 现在可以照着试的全部地址：在用的那条排第一。
 *
 * 旧数据（只有 `urls`）和刚配对出来的设备走的都是同一条路 —— `custom` / `hidden` 是后来
 * 才有的字段，不在的时候等同于空。
 */
export function addressList(book: AddressBook): string[] {
  const all = normalizeAddresses({
    baseUrl: book.baseUrl,
    urls: [...(book.urls ?? []), ...(book.custom ?? [])],
  });
  const hidden = book.hidden ?? [];
  // 在用的那条永远留着：它不在这份单子上就没有「现在连的是哪」了
  return all.filter((u) => u === book.baseUrl || !hidden.includes(u));
}

/**
 * 服务端 ping 回来一份新的地址表：和读者那份记忆合起来。
 *
 * 返回的 `urls` 是合并后的全量（`urls` 的约定），`custom` / `hidden` 原样留着等下一次。
 */
export function mergeServerUrls<T extends AddressBook>(book: T, serverUrls: string[]): T {
  const hidden = new Set(book.hidden ?? []);
  const urls = normalizeAddresses({
    baseUrl: book.baseUrl,
    urls: [...serverUrls, ...(book.custom ?? [])],
  }).filter((u) => u === book.baseUrl || !hidden.has(u));
  return { ...book, urls };
}

/**
 * 一条手输的地址整理成能照着试的形状。
 *
 * 没写 scheme 就补 `http://`（这台机器的接口是明文 HTTP，443 那套不适用）；带路径的不收 ——
 * 请求都是拼在这个前缀后面的，多一段路径只会让每条请求都落空。
 */
export function parseManualAddress(raw: string): string | null {
  const s = raw.trim();
  if (!s) return null;
  const withScheme = /^[a-z][a-z0-9+.-]*:\/\//i.test(s) ? s : `http://${s}`;
  const url = withScheme.replace(/\/+$/, '');
  return /^https?:\/\/[^/\s?#]+$/.test(url) ? url : null;
}

const BAD_SHAPE = '地址要写成 http://192.168.1.10:8787 这样';
const ALREADY_THERE = '这条地址已经在列表里了';

/**
 * 收尾：把合并结果写回 `urls`。
 *
 * 连接那一路（`fastestPairing` / `rotate`）只读 `baseUrl` + `urls`，从来不看 `custom` ——
 * 所以改完地址簿必须把它重新算一遍，否则读者刚加的那条永远不会被试着连。
 */
function finalized(book: AddressBook): AddressBook {
  return { ...book, urls: addressList(book) };
}

/** 加一条读者自己输的地址。已经有的地址不重复加。 */
export function addAddress(book: AddressBook, raw: string): AddressChange {
  const url = parseManualAddress(raw);
  if (!url) return { error: BAD_SHAPE };
  if (addressList(book).includes(url)) return { error: ALREADY_THERE };
  const custom = [...(book.custom ?? []), url];
  // 之前删过同一条：现在读者又加回来，那条「别再列出来」的记录就该撤掉
  const hidden = (book.hidden ?? []).filter((u) => u !== url);
  return {
    book: finalized({ ...book, custom, hidden: hidden.length > 0 ? hidden : undefined }),
    probe: url,
  };
}

/**
 * 把一条地址改成另一条。
 *
 * 改的是服务端报的那条时，原地址要进 `hidden` —— 否则下一次 ping 它又回来了，读者会看到
 * 「改了，但两条都在」。改的是自己加的那条时，替换掉即可。
 */
export function editAddress(book: AddressBook, oldUrl: string, raw: string): AddressChange {
  const url = parseManualAddress(raw);
  if (!url) return { error: BAD_SHAPE };
  if (url === oldUrl) return { book };
  if (addressList(book).includes(url)) return { error: ALREADY_THERE };

  const wasCustom = (book.custom ?? []).includes(oldUrl);
  const custom = wasCustom
    ? (book.custom ?? []).map((u) => (u === oldUrl ? url : u))
    : [...(book.custom ?? []), url];
  const hidden = (book.hidden ?? []).filter((u) => u !== url);
  if (!wasCustom) hidden.push(oldUrl);

  return {
    book: finalized({
      ...book,
      baseUrl: book.baseUrl === oldUrl ? url : book.baseUrl,
      custom,
      hidden: hidden.length > 0 ? hidden : undefined,
    }),
    probe: url,
  };
}

/** 删掉一条地址。最后一条不能删 —— 没有地址就再也连不上这台电脑了。 */
export function removeAddress(book: AddressBook, url: string): AddressChange {
  const rest = addressList(book).filter((u) => u !== url);
  if (rest.length === 0) return { error: '至少要留一条地址' };

  const custom = (book.custom ?? []).filter((u) => u !== url);
  const hidden = (book.hidden ?? []).includes(url) ? (book.hidden ?? []) : [...(book.hidden ?? []), url];
  return {
    book: finalized({
      ...book,
      // 删的正好是在用的那条：换到剩下的第一条，否则这台电脑就没有入口了
      baseUrl: book.baseUrl === url ? rest[0] : book.baseUrl,
      custom: custom.length > 0 ? custom : undefined,
      hidden,
    }),
  };
}
