import "./avatar.css";

/** A gradient or a picture. To show it, picture is an address. To save a new one, it is a PNG in base64. */
export type AvatarLook = { gradient?: number; picture?: string };

export function Avatar({ gradient = 0, picture }: AvatarLook) {
  return picture ? (
    <img alt="" className="avatar" src={picture} />
  ) : (
    <span aria-hidden="true" className={"avatar project-gradient a" + gradient} />
  );
}
